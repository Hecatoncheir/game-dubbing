package dub

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/models"
)

func TestMCPFolderSelection(t *testing.T) {
	tree := &dubFolders{dirs: map[string]*dubFolder{
		".": {count: 3}, "act": {count: 1}, "act/sub": {count: 1},
		"act-other": {count: 1}, "final": {count: 1}, "empty": {},
	}}
	dirs, err := tree.selection([]string{"final", "act/sub", "act-other", "act", "final"})
	if err != nil || !slices.Equal(dirs, []string{"act", "act-other", "final"}) {
		t.Fatal(dirs, err)
	}
	dirs, err = tree.selection([]string{"final", "."})
	if err != nil || !slices.Equal(dirs, []string{"."}) {
		t.Fatal(dirs, err)
	}
	for _, invalid := range [][]string{nil, {""}, {"empty"}, {"../outside"}, {"act", "act/unknown"}} {
		if _, err := tree.selection(invalid); err == nil {
			t.Fatalf("принята очередь %v", invalid)
		}
	}
}

func TestMCPAcceptsPresetVoiceWithoutFingerprint(t *testing.T) {
	ctx := context.Background()
	p, item, _ := reviewFixture(t)
	l := item.line
	if err := os.Remove(p.file(p.Paths.Characters, "hero.json")); err != nil {
		t.Fatal(err)
	}
	b, _, err := p.takeBasis(l)
	if err != nil {
		t.Fatal(err)
	}
	wav := testPCM(7, 8, 9)
	take := reviewTake{ID: l.ID, Text: "Проверка.", Spoken: "Проверка.", Audio: textDigest(wav), Speed: 1, Engine: models.Piper, Basis: &b}
	if err := atomicWrite(p.reviewPath(l.ID, "mcp/"+take.Audio+".wav"), wav); err != nil {
		t.Fatal(err)
	}
	key := signature(take)
	if err := writeTake(p.reviewPath(l.ID, "mcp/"+key+".json"), take); err != nil {
		t.Fatal(err)
	}

	game := filepath.Base(p.root)
	api := dubbingMCP{filepath.Dir(p.root)}
	if _, err := api.selectTake(ctx, choiceArg{Game: game, ID: l.ID, Take: key, Revision: signature(b)}); err != nil {
		t.Fatal(err)
	}
	p, err = api.profile(game)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.inspect(withEngine(ctx, omniVoice)); err != nil {
		t.Fatal(err)
	}
	state := p.Progress.Lines[l.ID]
	if state.State != "ready" || state.PresetEngine != models.Piper {
		t.Fatalf("принятая проба должна быть готова при любом выбранном движке: %+v", state)
	}
	character := p.Characters[l.Character]
	character.PiperVoice = "irina"
	p.Characters[l.Character] = character
	if changed := p.inspectLine(l, state); changed.State == "ready" {
		t.Fatal("смена голоса Piper должна требовать новую озвучку")
	}
}

func TestMCPCompareAndSelectEarlierTake(t *testing.T) {
	ctx := context.Background()
	p, item, _ := reviewFixture(t)
	api := dubbingMCP{filepath.Dir(p.root)}
	game := filepath.Base(p.root)
	id := item.line.ID
	b, _, err := p.takeBasis(item.line)
	if err != nil {
		t.Fatal(err)
	}
	variant := func(text string) string {
		wav := []byte(text)
		v := reviewTake{ID: id, Text: text, Spoken: text, Audio: textDigest(wav), Speed: 1.75, Engine: "cosyvoice3", Basis: &b}
		if err := atomicWrite(p.reviewPath(id, "mcp/"+v.Audio+".wav"), wav); err != nil {
			t.Fatal(err)
		}
		key := signature(v)
		if err := writeTake(p.reviewPath(id, "mcp/"+key+".json"), v); err != nil {
			t.Fatal(err)
		}
		return key
	}
	first := variant("П+ервый.")
	second := variant("Втор+ой.")
	if first == second {
		t.Fatal("перезаписана первая проба")
	}
	found, err := api.search(ctx, searchArg{Game: game, Query: "текущий", Character: item.line.Character})
	if err != nil || found["total"] != 1 {
		t.Fatal(found, err)
	}
	queue, err := api.review(ctx, reviewArg{Game: game, MinSpeed: 1.5})
	if err != nil || queue["total"] != 1 {
		t.Fatal(queue, err)
	}
	choice := choiceArg{Game: game, ID: id, Take: first, Revision: signature(b)}
	prepared := p.file(p.Paths.DubText, id+".txt")
	if err := atomicWrite(prepared, []byte("Новая правка")); err != nil {
		t.Fatal(err)
	}
	if _, err := api.selectTake(ctx, choice); err == nil {
		t.Fatal("устаревшая проба принята")
	}
	if err := atomicWrite(prepared, []byte(b.Prepared)); err != nil {
		t.Fatal(err)
	}
	if _, err := api.selectTake(ctx, choice); err != nil {
		t.Fatal(err)
	}
	txt, _ := readTextFile(prepared)
	wav, _ := os.ReadFile(p.file(p.Paths.Translate, id+".wav"))
	if txt != "П+ервый." || string(wav) != txt {
		t.Fatal(txt, string(wav))
	}
	queue, err = api.review(ctx, reviewArg{Game: game})
	if err != nil || queue["total"] != 0 {
		t.Fatal(queue, err)
	}
}

func TestMCPSearchCombinesDubTextAndFilters(t *testing.T) {
	p, item, _ := reviewFixture(t)
	api := dubbingMCP{filepath.Dir(p.root)}
	if err := atomicWrite(p.file(p.Paths.DubText, item.line.ID+".txt"), []byte("Прол+ог.")); err != nil {
		t.Fatal(err)
	}
	base := searchArg{Game: filepath.Base(p.root), Query: "ПРОЛОГ", Folder: "s", Character: item.line.Character, DubText: true, Dubbed: true}
	for _, tc := range []struct {
		name string
		edit func(*searchArg)
		want int
	}{
		{"ударение и регистр", func(_ *searchArg) {}, 1},
		{"соседний эпизод", func(a *searchArg) { a.Folder = "other" }, 0},
		{"другой персонаж", func(a *searchArg) { a.Character = "other" }, 0},
		{"исключить текст перевода", func(a *searchArg) { a.Query = "текущий" }, 0},
		{"поиск во всех текстах", func(a *searchArg) { a.Query, a.DubText = "текущий", false }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := base
			tc.edit(&args)
			found, err := api.search(context.Background(), args)
			if err != nil || found["total"] != tc.want {
				t.Fatal(found, err)
			}
		})
	}
}

func TestMCPJobLivenessAndStop(t *testing.T) {
	root := t.TempDir()
	a := dubbingMCP{root}
	id, _ := jobID()
	game := "Game"
	if err := os.Mkdir(filepath.Join(root, game), 0700); err != nil {
		t.Fatal(err)
	}
	arg := jobArg{game, id}
	dir, err := a.jobDir(arg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := createJobLease(filepath.Join(dir, "alive"))
	if err != nil {
		t.Fatal(err)
	}
	if err = saveJSON(filepath.Join(dir, "status.json"), jobReport{Job: id, State: "running"}); err != nil {
		t.Fatal(err)
	}
	if _, err = a.stop(context.Background(), arg); err != nil {
		t.Fatal(err)
	}
	s, err := jobState(dir)
	if err != nil || s.State != "stopping" {
		t.Fatal(s, err)
	}
	f.Close()
	s, err = jobState(dir)
	if err != nil || s.State != "interrupted" {
		t.Fatal(s, err)
	}
	if _, err = a.jobDir(jobArg{game, "../../data"}); err == nil {
		t.Fatal("принят посторонний путь")
	}
	if _, err = a.root("../Game"); err == nil {
		t.Fatal("принят посторонний профиль")
	}
}

func TestLoRAReuseAcrossEpisodes(t *testing.T) {
	p := profile{root: t.TempDir(), spec: spec{Characters: map[string]character{"hero": {}}, Paths: gamePaths{Characters: "characters", Original: "original"}, Lines: []lineSpec{{ID: "episode-04/new", Character: "hero"}}}}
	// Каталог вместо WAV вызвал бы ошибку при открытии выборки.
	if err := os.MkdirAll(p.file(p.Paths.Original, "episode-04/new.wav"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, engine := range []ttsEngine{qwenTTS, cosyVoice, fishS2} {
		p.engine = engine
		ctx := withEngine(context.Background(), engine)
		if err := p.indexCorpora(ctx); err == nil {
			t.Fatal("для отсутствующей LoRA ожидается обход оригиналов")
		}
		data := []byte(engine.String())
		s := adapterState{Input: strings.Repeat("a", 64), Clips: 96, Seconds: 210, AdapterSHA: textDigest(data)}
		cached := p.adapterFile("hero", s.Input)
		if err := atomicWrite(cached, data); err != nil {
			t.Fatal(err)
		}
		if err := saveJSON(filepath.Join(p.adapterDir("hero"), "state.json"), s); err != nil {
			t.Fatal(err)
		}
		if err := p.prepareTakeAdapters(ctx); err != nil {
			t.Fatal(err)
		}
		if len(p.corpora) != 0 || p.takeAdapter("hero") != cached {
			t.Fatal("готовая LoRA поставлена на повторное обучение")
		}
		if err := atomicWrite(cached, []byte("повреждено")); err != nil {
			t.Fatal(err)
		}
		if err := p.indexCorpora(ctx); err == nil {
			t.Fatal("повреждённые веса помечены готовыми")
		}
	}
}
