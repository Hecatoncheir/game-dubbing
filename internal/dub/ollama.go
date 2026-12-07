package dub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
	"unicode"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

// У закреплённой GigaChat 26 блоков deepseek2 и выходной слой.
const gigaChatGPULayers = 27
const chatKeepAlive = 5 * time.Second

const model = "hf.co/ai-sage/GigaChat3.1-10B-A1.8B-GGUF:Q4_K_M"

var ollama = &http.Client{Timeout: 3 * time.Minute}
var missingModel = errors.New("модель отсутствует в Ollama")
var errOllamaBusy = errors.New("Ollama временно недоступна")

func ollamaRequest(ctx context.Context, client *http.Client, route string, payload, result any) error {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		method, body = http.MethodPost, bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, ollamaURL+route, body)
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
		if route == "chat" && resp.StatusCode >= 500 && models.DeviceFrom(ctx) == models.GPU {
			msg := strings.ToLower(string(body))
			if strings.Contains(msg, "out of memory") || strings.Contains(msg, "cudaerrormemoryallocation") {
				return fmt.Errorf("%w: Ollama вернула %s: %s", errVRAM, resp.Status, body)
			}
		}
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return fmt.Errorf("%w: %s: %s", errOllamaBusy, resp.Status, body)
		}
		return fmt.Errorf("Ollama вернула %s: %s", resp.Status, body)
	}
	return json.NewDecoder(resp.Body).Decode(result)
}

func postChat(ctx context.Context, payload map[string]any, expected models.Device) (string, error) {
	var result struct{ Message struct{ Content string } }
	send := func() error {
		if err := admitChat(ctx); err != nil {
			return err
		}
		if err := prepareChatRAM(ctx); err != nil {
			return err
		}
		return ollamaRequest(ctx, ollama, "chat", payload, &result)
	}
	err := send()
	if errors.Is(err, missingModel) {
		activity.Printf(ctx, "Ollama загружает %s\n", model)
		if err = pullGigaChat(ctx); err != nil {
			return "", err
		}
		err = send()
	}
	if err != nil {
		return "", err
	}
	if err := checkOllamaDevice(ctx, expected); err != nil {
		return "", err
	}
	if g, ok := ctx.Value(vramKey{}).(*vramGuard); ok {
		g.chatUntil = time.Now().Add(chatKeepAlive + 2*time.Second)
	}
	if g, ok := ctx.Value(chatRAMKey{}).(*chatRAM); ok && models.DeviceFrom(ctx) == models.CPU {
		g.cpuExpires = time.Now().Add(chatKeepAlive)
	}
	return result.Message.Content, nil
}

// Ollama может разместить часть модели на CPU даже при запросе GPU.
type loadedModel struct {
	Name    string
	Size    int64
	VRAM    int64     `json:"size_vram"`
	Context int       `json:"context_length"`
	Expires time.Time `json:"expires_at"`
}

func loadedGigaChat(ctx context.Context) (loadedModel, error) {
	var status struct{ Models []loadedModel }
	if err := ollamaRequest(ctx, ollama, "ps", nil, &status); err != nil {
		if cause := context.Cause(ctx); cause != nil && (errors.Is(err, ctx.Err()) || errors.Is(err, cause)) {
			return loadedModel{}, cause
		}
		return loadedModel{}, fmt.Errorf("%w: проверка устройства Ollama: %w", models.ErrDeviceUnavailable, err)
	}
	for _, entry := range status.Models {
		if strings.EqualFold(entry.Name, model) && entry.Size > 0 {
			return entry, nil
		}
	}
	return loadedModel{}, nil
}

func checkOllamaDevice(ctx context.Context, device models.Device) error {
	loaded, err := loadedGigaChat(ctx)
	if err != nil {
		return err
	}
	if loaded.Size == 0 {
		return fmt.Errorf("%w: Ollama не подтвердила устройство для %s", models.ErrDeviceUnavailable, model)
	}
	if device == models.Hybrid {
		activity.Log(ctx, "Размещение GigaChat", "GPU, %", 100*float64(loaded.VRAM)/float64(loaded.Size))
		if loaded.VRAM < loaded.Size {
			activity.Printf(ctx, "Гибрид · Ollama разместила %.0f%% GigaChat на GPU, остальное на CPU\n", 100*float64(loaded.VRAM)/float64(loaded.Size))
		}
		return nil
	}
	if device == models.CPU && loaded.VRAM == 0 || device == models.GPU && loaded.VRAM >= loaded.Size {
		return nil
	}
	return fmt.Errorf("%w: выбран %s, но Ollama разместила в видеопамяти %.0f%% GigaChat. Проверьте вывод ollama ps и свободную видеопамять", models.ErrDeviceUnavailable, device, 100*float64(loaded.VRAM)/float64(loaded.Size))
}

func admitChat(ctx context.Context) error {
	g, _ := ctx.Value(vramKey{}).(*vramGuard)
	if g == nil {
		return nil
	}
	loaded, err := loadedGigaChat(ctx)
	if err != nil {
		return err
	}
	// Оценка для закреплённой GGUF Q4_K_M (~6175 МиБ) с контекстом 4096,
	// KV-кешем и служебными буферами. Повторный запрос использует уже загруженные слои.
	need := uint64(6912 * mib)
	if loaded.Size > 0 && loaded.VRAM >= loaded.Size && loaded.Context == 4096 && time.Until(loaded.Expires) > time.Second {
		need = 128 * mib
	}
	_, err = gpuBudget(ctx, need, "GigaChat")
	if err != nil && ctx.Err() == nil && g.speech != nil && g.speech.initialized {
		activity.Printf(ctx, "Освобождаю голосовые модели перед запросом GigaChat\n")
		g.speech.close()
		_, err = gpuBudget(ctx, need, "GigaChat")
	}
	return err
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
	if models.DeviceFrom(ctx) == models.CosyAuto {
		ctx = models.WithDevice(ctx, models.Hybrid)
	}
	prop := map[string]any{"type": "string"}
	if field == "reading" {
		prop["pattern"] = russianReading.String()
	}
	if len(choices) > 0 {
		prop["enum"] = choices
	}
	format := map[string]any{"type": "object", "properties": map[string]any{field: prop}, "required": []string{field}, "additionalProperties": false}
	payload := map[string]any{
		"model": model, "stream": false, "format": format, "keep_alive": chatKeepAlive.String(),
		"messages": []map[string]string{{"role": "system", "content": instruction + " Ответь кратким JSON по схеме, без пояснений."}, {"role": "user", "content": input}},
	}
	preferred := models.DeviceFrom(ctx)
	var text string
	send := func(ctx context.Context) error {
		options := map[string]any{"temperature": 0.2, "seed": seed, "num_predict": 512, "num_gpu": 0}
		if models.DeviceFrom(ctx) == models.GPU {
			options["num_gpu"], options["num_ctx"] = -1, 4096
			if preferred == models.Hybrid {
				options["num_gpu"] = gigaChatGPULayers
			}
		}
		payload["options"] = options
		var err error
		expected := models.DeviceFrom(ctx)
		if preferred == models.Hybrid && expected == models.GPU {
			expected = models.Hybrid
		}
		text, err = postChat(ctx, payload, expected)
		return err
	}
	err := retryOllama(ctx, func() error { return onChatDevice(ctx, send) })
	return text, err
}

func retryOllama(ctx context.Context, send func() error) error {
	delay := time.Second
	for attempt := 1; ; attempt++ {
		err := send()
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		var netErr net.Error
		transient := errors.Is(err, errOllamaBusy) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
			errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &netErr) && netErr.Timeout())
		if !transient {
			return err
		}
		optional, _ := ctx.Value(optionalChatKey{}).(bool)
		if !optional && errors.Is(err, syscall.ECONNREFUSED) {
			activity.Printf(ctx, "Ожидаю запуска Ollama · повтор через %s\n", delay)
		} else if attempt >= 3 {
			return err
		} else {
			activity.Printf(ctx, "Повтор запроса к Ollama · %v\n", err)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-activity.StopRequested(ctx):
			return context.Canceled
		case <-time.After(delay):
		}
		delay = min(30*time.Second, delay*2)
	}
}

// Контроль видеопамяти ограничен одним запросом: его отмена не прерывает
// процессорный синтез. При отмене всей операции повторный запрос не отправляется.
func onChatDevice(ctx context.Context, send func(context.Context) error) error {
	if models.DeviceFrom(ctx) != models.Hybrid {
		return send(ctx)
	}
	if recovering, _ := ctx.Value(ramRecoveryKey{}).(bool); recovering {
		return send(models.WithDevice(ctx, models.CPU))
	}
	// После выгрузки CosyVoice на GPU снова появляется место. Для следующего
	// запроса той же серии используем уже загруженную копию GigaChat на CPU.
	if g, ok := ctx.Value(chatRAMKey{}).(*chatRAM); ok && time.Until(g.cpuExpires) > time.Second {
		return send(models.WithDevice(ctx, models.CPU))
	}
	err := withVRAM(models.WithDevice(ctx, models.GPU), send)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if !errors.Is(err, errVRAM) {
		return err
	}
	activity.Printf(ctx, "Гибрид · GigaChat переходит на CPU: %v\n", err)
	return send(models.WithDevice(ctx, models.CPU))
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
