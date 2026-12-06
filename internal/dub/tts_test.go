package dub

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
)

func TestEngineSelectionAndInstallOffer(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		args   []string
		tts    ttsEngine
		device models.Device
	}{
		{nil, cosyVoice, models.Hybrid},
		{[]string{"--device", "cpu", "--tts=qwen3-tts"}, qwenTTS, models.CPU},
		{[]string{"--tts", "cosyvoice3", "--device=gpu"}, cosyVoice, models.GPU},
	} {
		got, args, err := deviceArgs(ctx, append(tc.args, "game"))
		if err != nil || !slices.Equal(args, []string{"game"}) || engineFrom(got) != tc.tts || models.DeviceFrom(got) != tc.device {
			t.Fatal(tc.args, args, err, engineFrom(got), models.DeviceFrom(got))
		}
	}
	for _, args := range [][]string{{"--tts"}, {"--tts=other"}} {
		if _, _, err := deviceArgs(ctx, args); err == nil {
			t.Fatal(args)
		}
	}
	m := dashboard{ctx: ctx, startupPrompt: true}
	lib := library{env: environment{{"CosyVoice", speech, false, "cosy"}}}
	if cmd := m.afterScan(lib); cmd != nil || m.page != installPage || len(m.steps) != 1 || !strings.Contains(m.steps[0].label, "CosyVoice") {
		t.Fatal("установка выбранной модели требует подтверждения", m.page, m.steps)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Е")})
	if cmd == nil || engineFrom(m.selection()) != qwenTTS {
		t.Fatal("движок меню не сменился")
	}
}

func TestSeparateAdapterCachesAndFolderResume(t *testing.T) {
	p := profile{root: t.TempDir(), spec: spec{Characters: map[string]character{"hero": {}}, Paths: gamePaths{Characters: "characters"}}}
	ctx := context.Background()
	state := lineState{Input: "text", Audio: "wav"}
	var firstKey string
	for _, engine := range []ttsEngine{qwenTTS, cosyVoice, qwenTTS, cosyVoice} {
		selected := withEngine(ctx, engine)
		if err := p.indexCorpora(selected); err != nil {
			t.Fatal(err)
		}
		corpus := p.corpora["hero"]
		if engine == qwenTTS {
			firstKey = corpus.key
			want := p.file("characters", filepath.Join("hero", corpus.key+".gguf"))
			if p.adapterFile("hero", corpus.key) != want || folderTakeKey(selected, state) != signature(state.Input, state.Audio) {
				t.Fatal("несовместимость с сохранённым прогрессом Qwen")
			}
		} else {
			want := p.file("characters", filepath.Join("hero", "cosyvoice3", corpus.key+".safetensors"))
			if corpus.key == firstKey || p.adapterFile("hero", corpus.key) != want || folderTakeKey(selected, state) == signature(state.Input, state.Audio) {
				t.Fatal("пересечение данных двух движков")
			}
			if other, err := p.cachedAdapter("hero", firstKey); err != nil || other.Input != "" {
				t.Fatal(other, err)
			}
		}
		if err := p.prepareAdapters(selected); err != nil {
			t.Fatal(err)
		}
		found, err := p.cachedAdapter("hero", corpus.key)
		if err != nil || found.Input != corpus.key || found.AdapterSHA != "" {
			t.Fatal(engine, found, err)
		}
	}
}

func TestCosyPromptKeepsSpellingAndPunctuation(t *testing.T) {
	for in, want := range map[string]string{
		"М+еньше вод+ы!":                 "Меньше воды!",
		"Супер! Ты прирождённый мАстер!": "Супер! Ты прирождённый мастер!",
		"Гондо́н. Где РФ?":               "Гондон. Где РФ?",
		"+Окна...":                       "Окна...",
	} {
		if got := cosyPrompt(in); got != want {
			t.Errorf("%q: %q, ожидалось %q", in, got, want)
		}
	}
}
