package dub

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestRequirementsForStage(t *testing.T) {
	p := &profile{spec: spec{Lines: []lineSpec{{ID: "intro"}}, Progress: progress{Characters: map[string]string{"hero": "ready"}, Lines: map[string]lineState{}}}}
	for _, tc := range []struct {
		stage, state string
		translated   bool
		want         needs
	}{
		{"characters", "pending_source", false, 0},
		{"build", "pending_dub", true, speech | accents},
		{"adapt", "pending_adaptation", true, chat | timing},
		{"adapt", "pending_dub", true, accents},
		{"build", "pending_source", false, asr | chat | speech | timing},
		{"text", "pending_translation", false, chat},
		{"pack", "ready", true, 0},
		{"build", "ready", true, accents},
	} {
		p.Progress.Lines["intro"] = lineState{State: tc.state, Translated: tc.translated, Adapted: tc.state == "pending_dub" || tc.state == "ready"}
		if got := needed(p, tc.stage); got != tc.want {
			t.Errorf("%s/%s: %v, ожидалось %v", tc.stage, tc.state, got, tc.want)
		}
	}
}

func TestStressForAllGames(t *testing.T) {
	p := &profile{spec: spec{Lines: []lineSpec{{ID: "one"}}, Progress: progress{Adapted: 1, Lines: map[string]lineState{"one": {Adapted: true}}}}}
	m := dashboard{game: 2, library: library{games: []gameEntry{{root: "A", profile: p}, {root: "B", profile: p}}}}
	if !slices.Contains(m.availableStages(), stressAction) || m.requirements("stress") != accents {
		t.Fatal("разметка должна быть доступна для всех игр с зависимостями этапа ударений")
	}
	r := newRunProgress(stressAction.label, stressAction.id, m.games)
	if len(r.plan) != 2 || r.plan[workKey{"A", accentStage}] != (count{0, 1}) || r.plan[workKey{"B", accentStage}] != (count{0, 1}) {
		t.Fatal(r.plan)
	}
}

func TestReadingForVoskOnlyDuringAdaptation(t *testing.T) {
	v := testReadingFrontend()
	p := &profile{root: t.TempDir(), spec: spec{Paths: gamePaths{TranslateText: "texts"}, Lines: []lineSpec{{ID: "one", Exact: true}}, Progress: progress{Lines: map[string]lineState{}}}}
	if err := atomicWrite(p.file("texts", "one.txt"), []byte("Скидка 40%.")); err != nil {
		t.Fatal(err)
	}
	p.Progress.Lines["one"] = lineState{State: "pending_adaptation", Translated: true}
	p.needsReading = p.hasUnreadableLine(context.Background(), v)
	if needed(p, "adapt")&chat == 0 || needed(p, "text")&chat != 0 {
		t.Fatal("не учтено произношение для пробы Vosk")
	}
	p.Pronunciations = map[string]string{"40%": "сорок процентов"}
	if p.hasUnreadableLine(context.Background(), v) {
		t.Fatal("произношение уже задано")
	}
	p.Pronunciations = nil
	p.Progress.Lines["one"] = lineState{State: "pending_dub", Translated: true, Adapted: true}
	if p.hasUnreadableLine(context.Background(), v) || needed(p, "render")&chat != 0 {
		t.Fatal("для синтеза Qwen готового текста не нужен GigaChat")
	}
}

func TestConfirmInstallation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pacman"), []byte("#!/bin/sh\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	m := &dashboard{ctx: context.Background(), page: envPage, library: library{env: environment{
		{"FFmpeg", speech, false, "ffmpeg"}, {"ffprobe", speech, false, "ffmpeg"},
	}}}
	if cmd := m.open(); cmd != nil || m.page != installPage || len(m.steps) != 1 {
		t.Fatal("ожидался показ плана без запуска")
	}
	if !strings.HasSuffix(m.steps[0].label, "pacman -S --needed ffmpeg") {
		t.Fatal(m.steps[0].label)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.page != envPage || m.recheckNeeds != 0 {
		t.Fatal("отмена должна вернуть к окружению")
	}
	m.open()
	if cmd := m.open(); cmd == nil || m.recheckNeeds == 0 {
		t.Fatal("подтверждение должно запустить установку с повторной проверкой")
	}
}

func TestMenuImportsSubtitlesBeforeCheckingChat(t *testing.T) {
	dir := t.TempDir()
	p := &profile{root: dir, spec: spec{
		Subtitles: &subtitleSpec{Episodes: []int{5}},
		Lines:     []lineSpec{{ID: "one"}},
		Progress:  progress{Lines: map[string]lineState{"one": {State: "pending_translation"}}},
	}}
	m := &dashboard{ctx: context.Background(), page: stagesPage, stage: 3, library: library{
		games: []gameEntry{{root: dir, profile: p}},
		env: environment{
			{"repak", pakReader, true, "repak"},
			{"GigaChat", chat, false, "gigachat"},
		},
	}}
	if cmd := m.start(); cmd == nil || m.recheckNeeds != pakReader {
		t.Fatal("меню должно начать с импорта")
	}
	if err := atomicWrite(filepath.Join(dir, "subtitles/episode-05.tsv"), []byte("таблица")); err != nil {
		t.Fatal(err)
	}
	p.Progress.Lines["one"] = lineState{State: "pending_translation", Official: true}
	if cmd := m.afterScan(m.library); cmd == nil || m.page != stagesPage || m.recheckNeeds != 0 {
		t.Fatal("меню должно продолжить сборку без установки GigaChat")
	}
}

func TestMenuBounds(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := &dashboard{library: library{games: []gameEntry{{name: "Длинное название игры", profile: &profile{}}}}}
	for _, width := range []int{36, 52, 80, 120} {
		m.width, m.height = width, 18
		for _, page := range []screen{gamesPage, envPage, installPage, problemPage} {
			m.page = page
			lines := strings.Split(m.View(), "\n")
			if len(lines) > m.height {
				t.Fatalf("высота %d: %d", m.height, len(lines))
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > width || strings.Contains(line, "\x1b") {
					t.Fatalf("неверная ширина или цвет: %q", line)
				}
			}
		}
	}
}
