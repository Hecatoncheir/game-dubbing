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
		{[]string{"build"}, models.GPU},
		{[]string{"--device", "cpu", "build"}, models.CPU},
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
	m := &dashboard{ctx: ctx}
	key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("п")}
	if _, cmd := m.Update(key); cmd == nil || m.device != models.CPU || !m.loading {
		t.Fatal("не применён выбор CPU")
	}
	m.loading = false
	if _, cmd := m.Update(key); cmd == nil || m.device != models.GPU {
		t.Fatal("не применён выбор GPU")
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
			err := checkOllamaDevice(ctx)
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
			var data struct{ Options map[string]any }
			if err := json.NewDecoder(req.Body).Decode(&data); err != nil {
				return nil, err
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
