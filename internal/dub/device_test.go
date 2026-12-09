package dub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
)

func TestDeviceSelection(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		args   []string
		device models.Device
	}{
		{[]string{"build"}, models.CosyAuto},
		{[]string{"--device=hybrid", "build"}, models.Hybrid},
		{[]string{"--device", "cpu", "build"}, models.CPU},
		{[]string{"--device=cosy-auto", "build"}, models.CosyAuto},
		{[]string{"--device=GPU", "build"}, models.GPU},
	} {
		got, args, err := deviceArgs(ctx, tc.args)
		if err != nil || models.DeviceFrom(got) != tc.device || !slices.Equal(args, []string{"build"}) {
			t.Fatal(tc.args, args, err)
		}
	}
	for _, args := range [][]string{{"--device"}, {"--device", "other"}} {
		if _, _, err := deviceArgs(ctx, args); err == nil {
			t.Fatal(args)
		}
	}
	m := &dashboard{ctx: ctx, defaultDevice: true, device: cosyVoice.defaultDevice()}
	for _, e := range []ttsEngine{qwenTTS, sileroTTS, voxCPM, omniVoice} {
		want := e.defaultDevice()
		m.selectEngine(e)
		if m.device != want {
			t.Fatalf("движок %s: выбрано %s, ожидалось %s", m.engine, m.device, want)
		}
	}
	key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("в")}
	for _, want := range []models.Device{models.CPU, models.GPU, models.Hybrid} {
		m.loading = false
		if _, cmd := m.Update(key); cmd == nil || m.device != want || !m.loading {
			t.Fatal("не применён выбор", want)
		}
		for _, e := range engineChoices {
			m.selectEngine(e)
			if m.device != want {
				t.Fatal("потерян ручной выбор", want, m.engine)
			}
		}
	}
}

func TestOllamaStatusCancellation(t *testing.T) {
	original := ollama
	t.Cleanup(func() { ollama = original })
	offline := errors.New("соединение отклонено")
	for _, tc := range []struct {
		name       string
		stop       error
		transport  error
		wantDevice bool
	}{
		{"обычная остановка", context.Canceled, context.Canceled, false},
		{"резерв ОЗУ", errRAM, context.Canceled, false},
		{"резерв видеопамяти", errVRAM, errVRAM, true},
		{"сервер недоступен", nil, offline, true},
		{"отказ соединения при остановке", context.Canceled, offline, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithCancelCause(context.Background())
			defer stop(nil)
			ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != "/api/ps" {
					t.Fatalf("неожиданный запрос %s", req.URL.Path)
				}
				if tc.stop != nil {
					stop(tc.stop)
				}
				return nil, tc.transport
			})}
			err := checkOllamaDevice(ctx, models.CPU)
			if errors.Is(err, models.ErrDeviceUnavailable) != tc.wantDevice {
				t.Fatal(err)
			}
			if tc.transport == offline {
				if !errors.Is(err, offline) || activity.Canceled(err) {
					t.Fatal(err)
				}
			} else if err != tc.stop || activity.Canceled(err) != (tc.stop == context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestChatUsesSelectedDevice(t *testing.T) {
	original := ollama
	t.Cleanup(func() { ollama = original })
	for _, tc := range []struct {
		device       models.Device
		layers, vram int
		ok           bool
	}{
		{models.GPU, -1, 100, true}, {models.GPU, -1, 50, false}, {models.GPU, -1, 0, false},
		{models.CPU, 0, 0, true}, {models.CPU, 0, 100, false},
	} {
		ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodGet && req.URL.Path == "/api/ps" {
				return loadedModelResponse(tc.vram), nil
			}
			var data struct {
				KeepAlive string `json:"keep_alive"`
				Options   map[string]any
			}
			if err := json.NewDecoder(req.Body).Decode(&data); err != nil {
				return nil, err
			}
			if data.KeepAlive != "5s" {
				t.Errorf("%s: keep_alive = %q, ожидалось 5s", tc.device, data.KeepAlive)
			}
			if data.Options["num_gpu"] != float64(tc.layers) {
				return nil, fmt.Errorf("слои: %v", data.Options)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"message":{"content":"готово"}}`))}, nil
		})}
		text, err := requestChatField(models.WithDevice(context.Background(), tc.device), "line", "тест", "фраза", 42)
		if (err == nil) != tc.ok || tc.ok && text != "готово" || !tc.ok && !strings.Contains(err.Error(), "видеопамяти") {
			t.Fatal(tc, text, err)
		}
	}
}

func TestHybridRoutesOnlyChatThroughGPU(t *testing.T) {
	ctx := context.Background()
	if models.DeviceFrom(ctx).Speech() != models.CPU {
		t.Fatal("гибрид должен использовать CPU для речи")
	}
	for _, c := range []struct {
		free int
		want []models.Device
	}{{12288, []models.Device{models.GPU}}, {1600, []models.Device{models.GPU, models.CPU}}} {
		fakeNVIDIA(t, c.free)
		var visited []models.Device
		err := onChatDevice(ctx, func(ctx context.Context) error {
			visited = append(visited, models.DeviceFrom(ctx))
			_, err := gpuBudget(ctx, 6912*mib, "GigaChat")
			return err
		})
		if err != nil || !slices.Equal(visited, c.want) {
			t.Fatal(visited, err)
		}
	}
	outer, stop := context.WithCancel(ctx)
	calls := 0
	err := onChatDevice(outer, func(context.Context) error { calls++; stop(); return errVRAM })
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestHybridOllamaLayerRequest(t *testing.T) {
	original := ollama
	t.Cleanup(func() { ollama = original })
	for _, c := range []struct {
		name               string
		free, want, placed int
	}{
		{"видеокарта", 12000, gigaChatGPULayers, 100}, {"частичное размещение", 12000, gigaChatGPULayers, 50}, {"резерв", 1800, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeNVIDIA(t, c.free)
			chats := 0
			ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/api/ps" {
					if chats == 0 {
						return loadedModelResponse(0), nil
					}
					return loadedModelResponse(c.placed), nil
				}
				var payload struct {
					KeepAlive string `json:"keep_alive"`
					Options   struct {
						Layers int `json:"num_gpu"`
					}
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				if payload.KeepAlive != "5s" {
					t.Errorf("keep_alive = %q, ожидалось 5s", payload.KeepAlive)
				}
				if payload.Options.Layers != c.want {
					t.Errorf("получили %d слоёв, хотели %d", payload.Options.Layers, c.want)
				}
				chats++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"message":{"content":"готово"}}`))}, nil
			})}
			if text, err := requestChatField(context.Background(), "line", "проверка", "тест", 42); err != nil || text != "готово" || chats != 1 {
				t.Fatal(text, chats, err)
			}
		})
	}
}
