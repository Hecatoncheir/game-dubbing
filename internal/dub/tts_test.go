package dub

import (
	"context"
	"os"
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
		{[]string{"--tts=OmniVoice"}, omniVoice, models.CosyAuto},
		{[]string{"--tts=spero-1"}, spero, models.CosyAuto},
		{nil, omniVoice, models.CosyAuto},
		{[]string{"--tts=fish-s2-pro"}, fishS2, models.CosyAuto},
		{[]string{"--tts=voxcpm2"}, voxCPM, models.CosyAuto},
		{[]string{"--tts=cosyvoice3"}, cosyVoice, models.CosyAuto},
		{[]string{"--tts=qwen3-tts"}, qwenTTS, models.Hybrid},
		{[]string{"--tts=silero"}, sileroTTS, models.Hybrid},
		{[]string{"--tts=mms-tts-rus"}, mmsRussian, models.CPU},
		{[]string{"--tts=piper"}, piperTTS, models.CPU},
		{[]string{"--device", "cpu", "--tts=qwen3-tts"}, qwenTTS, models.CPU},
		{[]string{"--tts", "cosyvoice3", "--device=gpu"}, cosyVoice, models.GPU},
	} {
		got, args, err := deviceArgs(ctx, append(tc.args, "game"))
		if err != nil || !slices.Equal(args, []string{"game"}) || engineFrom(got) != tc.tts || models.DeviceFrom(got) != tc.device {
			t.Fatal(tc.args, args, err, engineFrom(got), models.DeviceFrom(got))
		}
	}
	for _, args := range [][]string{{"--tts"}, {"--tts=other"}, {"--device=cosy-auto", "--tts=silero"}} {
		if _, _, err := deviceArgs(ctx, args); err == nil {
			t.Fatal(args)
		}
	}
	m := dashboard{ctx: ctx, engine: engineFrom(ctx), startupPrompt: true}
	lib := library{env: environment{{"OmniVoice", speech, false, "omnivoice"}}}
	if cmd := m.afterScan(lib); cmd != nil || m.page != installPage || len(m.steps) != 1 || !strings.Contains(m.steps[0].label, "OmniVoice") {
		t.Fatal("установка выбранной модели требует подтверждения", m.page, m.steps)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	for i, want := range engineChoices {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Е")})
		if m.page != enginePage || engineChoices[m.engineIndex] != m.engine {
			t.Fatal("список не открылся на действующем движке")
		}
		m.inventory.items[want] = engineDisk{files: true, ready: true}
		m.Update(m.inventory)
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{rune('1' + i)}})
		if cmd != nil || m.loading || engineFrom(m.selection()) != want {
			t.Fatal("не применён выбор", want)
		}
	}
	for _, id := range []string{"omnivoice", "omnivoice-trainer"} {
		plan, err := installPlan(environment{{"OmniVoice", speech | training, false, id}})
		if err != nil || len(plan) != 1 || !strings.Contains(plan[0].label, "OmniVoice") {
			t.Fatal(id, plan, err)
		}
	}
}

func TestSeparateAdapterCachesAndFolderResume(t *testing.T) {
	p := profile{root: t.TempDir(), spec: spec{Characters: map[string]character{"hero": {}}, Paths: gamePaths{Characters: "characters"}}}
	ctx := context.Background()
	state := lineState{Input: "text", Audio: "wav"}
	var firstKey string
	for _, engine := range []ttsEngine{qwenTTS, cosyVoice, voxCPM, fishS2, spero, omniVoice, qwenTTS, cosyVoice, voxCPM, fishS2, spero, omniVoice} {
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
			subdir := "cosyvoice3"
			if engine == omniVoice {
				subdir = "omnivoice"
			}
			if engine == spero {
				subdir = "spero-1"
			}
			if engine == fishS2 {
				subdir = "fish-s2-pro"
			}
			if engine == voxCPM {
				subdir = "voxcpm2"
			}
			want := p.file("characters", filepath.Join("hero", subdir, corpus.key+".safetensors"))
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

func TestSileroStressAndVoicePreparation(t *testing.T) {
	for in, want := range map[string]string{
		"М+еньше вод+ы!":              "М+еньше вод+ы!",
		"МЕньше водЫ́!":               "М+еньше вод+ы!",
		"Куда́? РФ.":                  "Куд+а? РФ.",
		"+Окна, прирождённый мАстер.": "+окна, прирождённый м+астер.",
	} {
		if got := sileroPrompt(in); got != want {
			t.Errorf("%q: %q, ожидалось %q", in, got, want)
		}
	}
	ctx := withEngine(context.Background(), sileroTTS)
	p := profile{root: t.TempDir(), spec: spec{Lines: []lineSpec{{ID: "missing", Character: "hero"}}, Characters: map[string]character{"hero": {}}}}
	if err := p.prepareTakeAdapters(ctx); err != nil || len(p.corpora) != 0 || p.needsAdapters("lora") {
		t.Fatal("Silero начал подготовку LoRA", err)
	}
	r := recorder{}
	graphs := r.graphs("cache", false)
	if len(graphs) != 3 || graphs[0].session != &r.encoder || graphs[1].session != &r.watermark || graphs[2].session != &r.converter {
		t.Fatal("графы для переноса тембра", graphs)
	}
}

func TestSileroMenuUsesFingerprints(t *testing.T) {
	m := dashboard{page: stagesPage, library: library{games: []gameEntry{{profile: &profile{spec: spec{Lines: []lineSpec{{ID: "a"}}}}}}}}
	stageIndex := func(id string) int {
		return slices.IndexFunc(m.availableStages(), func(s gameStage) bool { return s.id == id })
	}
	m.stage = stageIndex("lora")
	if m.engine != cosyVoice || m.stage < 0 {
		t.Fatal("этап LoRA для CosyVoice")
	}
	m.selectEngine(qwenTTS)
	if m.engine != qwenTTS || m.stage != stageIndex("lora") {
		t.Fatal("этап LoRA для Qwen")
	}
	m.selectEngine(sileroTTS)
	if m.engine != sileroTTS || stageIndex("lora") >= 0 || m.stage != stageIndex("characters") {
		t.Fatal("выбор подготовки голосов для Silero")
	}
}

func TestVoxDirectionFromOriginalAndText(t *testing.T) {
	track := make([]voiceFrame, 65)
	for i := range track {
		track[i].hz = 160
		track[i].db = -12
	}
	for i := 20; i < 44; i++ {
		track[i].db = -70
	}
	opts := options{text: "Ты здесь?", subtitle: "(вздох) Ты здесь?"}
	direction := voxDirection(track, opts)
	for _, cue := range []string{"question", "pauses", "sigh"} {
		if !strings.Contains(direction, cue) {
			t.Errorf("Отсутствует %s в %q", cue, direction)
		}
	}
	if strings.Contains(direction, "whisper") {
		t.Fatal(direction)
	}
	opts.forceWhisper = true
	if !strings.Contains(voxDirection(track, opts), "whisper") {
		t.Fatal("не применён ручной выбор шёпота")
	}
}

func TestSperoRemembersStockAfterValidation(t *testing.T) {
	ctx := withEngine(context.Background(), spero)
	p := profile{root: t.TempDir(), spec: spec{Characters: map[string]character{"hero": {}}, Paths: gamePaths{Characters: "characters", Original: "original", OriginalText: "original_text"}}}
	if err := p.indexCorpora(ctx); err != nil {
		t.Fatal(err)
	}
	corpus := p.corpora["hero"]
	if err := os.MkdirAll(p.adapterDir("hero"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.saveCosyCheck(ctx, "hero", adapterState{Input: corpus.key, Clips: 40, Seconds: 120}, corpus.key, "выбран штатный голос"); err != nil {
		t.Fatal(err)
	}
	if err := p.indexCorpora(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found := p.corpora["hero"]; found || p.adapters["hero"].Check == nil {
		t.Fatal("повторный отбор проверенного корпуса", p.corpora, p.adapters)
	}
	if err := saveJSON(filepath.Join(p.adapterDir("hero"), "state.json"), adapterState{Input: corpus.key, Clips: 40, Seconds: 120, Check: &cosyCheck{Input: corpus.key, Sources: "другие исходники"}}); err != nil {
		t.Fatal(err)
	}
	// Если изменились метаданные, вычисляется полный ключ корпуса, прежде чем выбрать модель.
	if err := p.indexCorpora(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found := p.corpora["hero"]; !found {
		t.Fatal("пропущена повторная проверка изменённых исходников")
	}
}
