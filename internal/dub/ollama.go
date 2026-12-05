package dub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const model = "hf.co/ai-sage/GigaChat3.1-10B-A1.8B-GGUF:Q4_K_M"

const editInstruction = `Ты редактор русского дубляжа. Предложи три варианта, максимально близкие к русскому субтитру.
Первый вариант — самая маленькая правка, которая поможет попасть во время.
Во втором замени самую длинную часть фразы разговорным синонимом.
В третьем вырази те же мысли другими словами. Все три варианта должны различаться.
Учитывай замеры, меняй длину звучания за счёт слогов и пауз. Сохрани порядок смысловых частей,
имена, отрицания, шутки, отношение к собеседнику. Каждая мысль должна остаться в каждом варианте.
Сохраняй живую разговорную интонацию. Не добавляй сравнений или подробностей от себя.
Пиши с буквой ё. Заполни массив variants тремя новыми русскими репликами для произнесения вслух.`

const reviewInstruction = `Ты редактор дубляжа. Проверь каждый вариант по русскому субтитру и при наличии по оригиналу.
Пропусти только естественные реплики с теми же смысловыми частями и в том же порядке.
Отклони добавленные факты, новые метафоры, утрату похвалы, угрозы, отрицания или обращения,
если они важны в исходной сцене. В массиве accepted верни номера всех подходящих вариантов либо пустой список.`

var ollama = &http.Client{Timeout: 3 * time.Minute}
var missingModel = errors.New("модель отсутствует в Ollama")

func ollamaRequest(ctx context.Context, client *http.Client, route string, payload, result any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ollamaURL+route, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("запрос к Ollama: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		if route == "chat" && resp.StatusCode == http.StatusNotFound && strings.Contains(string(body), model) && strings.Contains(string(body), "not found") {
			return missingModel
		}
		return fmt.Errorf("Ollama вернула %s: %s", resp.Status, body)
	}
	return json.NewDecoder(resp.Body).Decode(result)
}

func postChat(ctx context.Context, payload map[string]any) (string, error) {
	var result struct{ Message struct{ Content string } }
	err := ollamaRequest(ctx, ollama, "chat", payload, &result)
	if !errors.Is(err, missingModel) {
		return result.Message.Content, err
	}
	fmt.Println("Ollama загружает", model)
	if err = pullGigaChat(ctx); err != nil {
		return "", err
	}
	err = ollamaRequest(ctx, ollama, "chat", payload, &result)
	return result.Message.Content, err
}

func pullGigaChat(ctx context.Context) error {
	var pull struct{ Status, Error string }
	if err := ollamaRequest(ctx, &http.Client{Timeout: time.Hour, Transport: ollama.Transport}, "pull", map[string]any{"model": model, "stream": false}, &pull); err != nil {
		return err
	}
	if pull.Status != "success" {
		return fmt.Errorf("загрузка GigaChat: %s %s", pull.Status, pull.Error)
	}
	return nil
}

func structuredChat(ctx context.Context, instruction, input, field string, schema map[string]any, temperature float64, seed int) (string, error) {
	format := map[string]any{"type": "object", "properties": map[string]any{field: schema}, "required": []string{field}, "additionalProperties": false}
	return postChat(ctx, map[string]any{
		"model": model, "stream": false, "format": format,
		"messages": []map[string]string{{"role": "system", "content": instruction + " Ответь кратким JSON по схеме, без пояснений."}, {"role": "user", "content": input}},
		"options":  map[string]any{"temperature": temperature, "seed": seed, "num_predict": 512},
	})
}

func translate(ctx context.Context, source string) (string, error) {
	const rules = "Переведи реплику персонажа на естественный русский для озвучивания. Сохрани смысл, интонацию и имена. Имена, числа и междометия запиши так, как их произносят по-русски. В поле translation верни только готовую реплику."
	var problem string
	for attempt := 0; attempt < 3; attempt++ {
		prompt := "Оригинальная реплика: " + source
		if attempt > 0 {
			prompt += "\nПредыдущий ответ отклонён: " + problem + ". Напиши реплику по-русски кириллицей."
		}
		content, err := structuredChat(ctx, rules, prompt, "translation", map[string]any{"type": "string"}, 0.2, 42+attempt)
		if err != nil {
			return "", err
		}
		var reply struct{ Translation string }
		if err = json.Unmarshal([]byte(content), &reply); err != nil {
			problem = "неверный формат ответа"
			continue
		}
		text := strings.TrimSpace(reply.Translation)
		if text == "" {
			problem = "модель вернула пустую строку"
			continue
		}
		if strings.IndexFunc(text, func(r rune) bool { return unicode.In(r, unicode.Cyrillic) }) < 0 {
			problem = "в ответе модели нет кириллицы"
			continue
		}
		return text, nil
	}
	return "", fmt.Errorf("GigaChat не перевёл реплику за 3 попытки: %s", problem)
}

func ask[T any](ctx context.Context, instruction string, input string, field string,
	arraySchema map[string]any, temperature float64, seed int) ([]T, error) {
	for retry := 0; retry < 2; retry++ {
		content, err := structuredChat(ctx, instruction, input, field, arraySchema, temperature, seed+retry)
		if err != nil {
			return nil, err
		}
		var reply map[string][]T
		if json.Unmarshal([]byte(content), &reply) == nil && reply[field] != nil {
			return reply[field], nil
		}
		fmt.Println("GigaChat вернул неполный ответ.")
	}
	return nil, nil
}

func rephrase(ctx context.Context, o options, target float64, takes []take, best take, attempt int) ([]string, error) {
	syllables := 0
	for _, letter := range strings.ToLower(best.Text) {
		if strings.ContainsRune("аеёиоуыэюя", letter) {
			syllables++
		}
	}
	direction := "короче"
	if best.Seconds <= target {
		direction = "длиннее"
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Русский субтитр: «%s»\nОригинал: «%s»\n", o.text, o.english)
	fmt.Fprintf(&prompt, "Цель: %.4f с. Ближайшая реплика: «%s» (%.3f с).\n", target, best.Text, best.Seconds)
	fmt.Fprintf(&prompt, "Сделай %s примерно на %.2f с. Ориентир — %d слогов.\nУже измерены:\n",
		direction, math.Abs(best.Seconds-target), max(1, int(math.RoundToEven(float64(syllables)*target/best.Seconds))))
	for _, t := range takes {
		fmt.Fprintf(&prompt, "– «%s» — %.3f с\n", t.Text, t.Seconds)
	}
	array := map[string]any{"type": "array", "minItems": 3, "maxItems": 3,
		"items": map[string]any{"type": "string", "maxLength": max(80, 3*utf8.RuneCountInString(o.text))}}
	return ask[string](ctx, editInstruction, prompt.String(), "variants", array, 0.5+0.1*float64(attempt), 42+attempt)
}

func review(ctx context.Context, o options, takes []take) ([]take, error) {
	if len(takes) == 0 {
		return nil, nil
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Русский субтитр: «%s»\nОригинал: «%s»\nВарианты для оценки:\n", o.text, o.english)
	for i, t := range takes {
		fmt.Fprintf(&prompt, "%d. %s\n", i+1, t.Text)
	}
	array := map[string]any{"type": "array", "maxItems": len(takes),
		"items": map[string]any{"type": "integer", "minimum": 1, "maximum": len(takes)}}
	indices, err := ask[int](ctx, reviewInstruction, prompt.String(), "accepted", array, 0, 42)
	if err != nil {
		return nil, err
	}
	var approved []take
	for _, i := range indices {
		if i >= 1 && i <= len(takes) {
			approved = append(approved, takes[i-1])
		}
	}
	return approved, nil
}
