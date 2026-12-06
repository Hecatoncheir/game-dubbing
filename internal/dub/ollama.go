package dub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"game-dubbing/internal/activity"
)

const model = "hf.co/ai-sage/GigaChat3.1-10B-A1.8B-GGUF:Q4_K_M"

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
	activity.Printf(ctx, "Ollama загружает %s\n", model)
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

func requestChatField(ctx context.Context, field, instruction, input string, seed int, choices ...string) (string, error) {
	prop := map[string]any{"type": "string"}
	if len(choices) > 0 {
		prop["enum"] = choices
	}
	format := map[string]any{"type": "object", "properties": map[string]any{field: prop}, "required": []string{field}, "additionalProperties": false}
	return postChat(ctx, map[string]any{
		"model": model, "stream": false, "format": format,
		"messages": []map[string]string{{"role": "system", "content": instruction + " Ответь кратким JSON по схеме, без пояснений."}, {"role": "user", "content": input}},
		"options":  map[string]any{"temperature": 0.2, "seed": seed, "num_predict": 512},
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
		content, err := requestChatField(ctx, "translation", rules, prompt, 42+attempt)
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
