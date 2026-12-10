package dub

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestFolderMenuRecursiveSelection(t *testing.T) {
	p := &profile{root: t.TempDir(), spec: spec{Paths: gamePaths{DubText: "texts/dub"}}}
	for _, id := range []string{"intro", "act/first", "act/scenes/second", "act/missing", "act-two/first"} {
		p.Lines = append(p.Lines, lineSpec{ID: id, Character: "hero"})
	}
	for _, id := range []string{"intro", "act/first", "act/scenes/second", "act/unknown", "act-two/first", "empty/notes"} {
		if err := atomicWrite(p.file(p.Paths.DubText, id+".txt"), []byte("Да!")); err != nil {
			t.Fatal(err)
		}
	}
	p.Progress.Characters = map[string]string{"hero": "ready", "other": "pending"}
	m := &dashboard{ctx: context.Background(), library: library{
		games: []gameEntry{{name: "Пример", root: p.root, profile: p}},
		env:   environment{{"GigaChat", chat, false, "pull"}},
	}, page: stagesPage, width: 80, height: 24}
	m.stage = slices.IndexFunc(m.availableStages(), func(s gameStage) bool { return s.id == folderStage })
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.page != folderPage || m.folder.scope != missingWAV || m.folder.forceSynthesis || m.folder.dir != "." || m.folder.tree.dirs["."].count != 4 {
		t.Fatal("дерево подготовленных текстов", m.page, m.folder)
	}
	key := func(s string) { m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}) }
	key("G")
	key("l")
	if m.folder.dir != "empty" || m.open() != nil || m.live != nil {
		t.Fatal("пустая директория запустила обработку")
	}
	key("h")
	key("g")
	key("g")
	key("j")
	key("l")
	if m.folder.dir != "act" || !strings.Contains(m.View(), "Озвучить эту директорию · реплик: 2") {
		t.Fatal(m.View())
	}
	if got := m.folder.tree.lines(p, m.folder.dir); !slices.Equal(got, p.Lines[1:3]) {
		t.Fatal("очередь включает другую ветку или реплику без TXT", got)
	}
	if n := m.folderNeeds(); n != speech|fitAudio|accents {
		t.Fatalf("для готовых TXT с готовым голосом запрошены лишние зависимости: %d", n)
	}
	key("j")
	key("l")
	if m.folder.dir != "act/scenes" || m.folder.index != 0 {
		t.Fatal(m.folder.dir)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.folder.dir != "act" || m.folder.index != 1 {
		t.Fatal("ожидался возврат к выбранной вложенной директории")
	}
	key("k")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.live == nil || m.live.operation != folderStage || !strings.Contains(m.live.label, "texts/dub/act") {
		t.Fatal("кнопка не запустила озвучку директории")
	}
	m.live.cancel()
}

func TestFolderRefreshCannotStartParent(t *testing.T) {
	p, _, _ := reviewFixture(t)
	m := &dashboard{ctx: context.Background(), library: library{
		games: []gameEntry{{root: p.root, profile: p}}, env: environment{},
	}}
	m.browseFolders(allPrepared)
	m.openFolder()
	if m.folder.dir != "s" {
		t.Fatal(m.folder.dir)
	}
	if err := os.Rename(p.file(p.Paths.DubText, "s"), p.file(p.Paths.DubText, "renamed")); err != nil {
		t.Fatal(err)
	}
	m.recheckNeeds = speech
	if cmd := m.afterScan(m.library); cmd != nil || m.live != nil || m.folder.dir != "." || m.recheckNeeds != 0 {
		t.Fatal("обновление должно отменить запуск исчезнувшей директории")
	}
}

func TestFolderMenuShowsRecursiveProgress(t *testing.T) {
	p := &profile{root: t.TempDir(), spec: spec{
		Paths: gamePaths{DubText: "texts", Translate: "audio"},
		Progress: progress{Lines: map[string]lineState{
			"other/one": {Translated: true},
		}},
	}}
	for _, id := range []string{"act/sub/one", "act/missing/two", "act/three", "other/one"} {
		p.Lines = append(p.Lines, lineSpec{ID: id})
	}
	for _, id := range []string{"act/sub/one", "empty/unknown", "other/one"} {
		if err := atomicWrite(p.file(p.Paths.DubText, id+".txt"), []byte("Да!")); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"act/sub/one", "empty/unknown", "other/one"} {
		if err := atomicWrite(p.file(p.Paths.Translate, id+".wav"), testPCM(1, 1, 2)); err != nil {
			t.Fatal(err)
		}
	}
	if err := atomicWrite(p.file(p.Paths.Translate, "act/three.wav"), []byte("повреждён")); err != nil {
		t.Fatal(err)
	}
	m := &dashboard{ctx: context.Background(), library: library{games: []gameEntry{{root: p.root, profile: p}}}, width: 110, height: 30}
	m.browseFolders(allPrepared)
	view := m.View()
	for _, label := range []string{
		"act/ · переведено 33% · готово WAV 33%",
		"empty/ · нет реплик",
		"other/ · переведено 100% · готово WAV 100%",
	} {
		if !strings.Contains(view, label) {
			t.Fatalf("в меню отсутствует %q\n%s", label, view)
		}
	}
	m.folder.marked = []string{"act", "other"}
	if !strings.Contains(m.View(), "переведено 50% · готово WAV 50%") {
		t.Fatal(m.View())
	}
	m.folder.marked = nil
	m.openFolder()
	if !strings.Contains(m.View(), "sub/ · переведено 100% · готово WAV 100%") {
		t.Fatal(m.View())
	}
}

func TestFolderMenuStartsMarkedEpisodesInOrder(t *testing.T) {
	p := &profile{root: t.TempDir(), spec: spec{Paths: gamePaths{DubText: "texts/dub"}}}
	for _, id := range []string{"episode-08/other", "episode-06/b", "episode-07/c", "episode-05/sub/a"} {
		p.Lines = append(p.Lines, lineSpec{ID: id, Character: "hero"})
		if err := atomicWrite(p.file(p.Paths.DubText, id+".txt"), []byte("Да!")); err != nil {
			t.Fatal(err)
		}
	}
	m := &dashboard{ctx: context.Background(), library: library{
		games: []gameEntry{{name: "Пример", root: p.root, profile: p}}, env: environment{},
	}, width: 90, height: 24}
	m.browseFolders(allPrepared)
	press := func(k tea.KeyType) { m.Update(tea.KeyMsg{Type: k}) }
	press(tea.KeyRight)
	press(tea.KeyDown)
	press(tea.KeySpace) // Сначала отмечена вложенная директория.
	press(tea.KeyLeft)
	press(tea.KeyDown)
	press(tea.KeyDown)
	press(tea.KeySpace)
	press(tea.KeyUp)
	press(tea.KeySpace)
	press(tea.KeySpace) // Снять отметку и выставить снова.
	press(tea.KeySpace)
	press(tea.KeyUp)
	press(tea.KeySpace) // Родитель включает вложенную директорию один раз.
	press(tea.KeyRight)
	press(tea.KeyDown)
	press(tea.KeySpace)
	want := []string{"episode-05", "episode-06", "episode-07"}
	if !slices.Equal(m.folder.marked, want) || m.live != nil {
		t.Fatal("выбор при переходах по дереву", m.folder.marked)
	}
	press(tea.KeyLeft)
	if !strings.Contains(m.View(), "[x] episode-06/") || !strings.Contains(m.View(), "реплик: 3") {
		t.Fatal(m.View())
	}
	if got := m.folder.tree.lines(p, m.folder.targets()...); !slices.Equal(got, []lineSpec{p.Lines[3], p.Lines[1], p.Lines[2]}) {
		t.Fatal("ожидались только отмеченные эпизоды по очереди", got)
	}
	press(tea.KeyEnter)
	if m.live == nil || !strings.Contains(m.live.label, strings.Join(want, ", ")) {
		t.Fatal("Enter на строке директории должен запускать весь выбор")
	}
	m.live.cancel()
}

func TestFolderResumesOnlyMatchingWAV(t *testing.T) {
	p, item, _ := reviewFixture(t)
	id := item.line.ID
	ctx := withEngine(context.Background(), qwenTTS)
	s := p.Progress.Lines[id]
	// Предыдущая попытка успела записать эту реплику до остановки.
	p.Progress.FolderRuns = map[string]map[string]string{"s": {id: signature(s.Input, s.Audio)}}
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	if err := renderFolders(ctx, p.root, allPrepared, true, "s"); err != nil {
		t.Fatal(err)
	}
	p, err := readProfile(p.root, "render")
	if err != nil || len(p.Progress.FolderRuns) != 0 || p.Progress.Lines[id] != s {
		t.Fatal("не восстановлена контрольная точка", err)
	}
	if err := acceptReview(p.root, item, originalChoice); err != nil {
		t.Fatal(err)
	}
	if err := renderFolders(ctx, p.root, missingWAV, false, "s"); err != nil {
		t.Fatalf("обычная озвучка должна пропустить выбранный оригинал: %v", err)
	}
	if err := atomicWrite(p.file(p.Paths.DubText, id+".txt"), []byte(" \n")); err != nil {
		t.Fatal(err)
	}
	err = renderFolders(ctx, p.root, allPrepared, true, "s")
	if err == nil || !strings.Contains(err.Error(), "пустой текст") {
		t.Fatal("новый запуск должен переозвучивать даже готовые реплики", err)
	}
	p, err = readProfile(p.root, "render")
	if err != nil {
		t.Fatal(err)
	}
	if wav, err := fileDigest(p.file(p.Paths.Translate, id+".wav")); err != nil || wav != p.Progress.Lines[id].Audio || !p.Progress.Lines[id].UseOriginal {
		t.Fatal("при ошибке потеряна оригинальная запись", err)
	}
}

func TestFolderEstimateFollowsSelectionAndIgnoresOldResults(t *testing.T) {
	p, _, _ := reviewFixture(t)
	m := &dashboard{ctx: context.Background(), library: library{games: []gameEntry{{root: p.root, profile: p}}}, width: 90, height: 24}
	m.stage = slices.IndexFunc(m.availableStages(), func(s gameStage) bool { return s.id == redubFolderStage })
	m.start()
	if m.page != folderPage || m.folder.scope != allPrepared || !m.folder.forceSynthesis {
		t.Fatal("переозвучка должна открывать выбор всех подготовленных реплик с новым синтезом")
	}
	first := m.syncFolderEstimate()
	old := m.estimate
	_, current := m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if current == nil || m.estimate == old || !slices.Equal(m.estimate.dirs, []string{"s"}) || first() != nil {
		t.Fatal("изменение выбора должно отменять старую проверку")
	}
	m.Update(folderEstimateMsg{request: old, result: &folderEstimate{synth: 123}})
	if !strings.Contains(m.View(), "Проверяю готовые WAV") {
		t.Fatal("меню приняло устаревшие счётчики", m.View())
	}
	m.Update(current())
	if !strings.Contains(m.View(), "скопировать 0 · оставить на месте 0 · озвучить 1") || m.live != nil {
		t.Fatal("ожидался прогноз выбранной директории до запуска", m.View())
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	if cmd == nil || !m.estimate.reuse || m.estimate.result != nil {
		t.Fatal("переключение U должно обновить прогноз")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.estimate != nil || cmd() != nil {
		t.Fatal("выход из меню должен отменить проверку")
	}
}

func TestFolderRejectsRedirectedOutput(t *testing.T) {
	p := &profile{root: t.TempDir(), spec: spec{Paths: gamePaths{Translate: "output"}}}
	base := p.file(p.Paths.Translate, "")
	if err := os.MkdirAll(filepath.Join(base, "sibling"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sibling", filepath.Join(base, "selected")); err != nil {
		t.Fatal(err)
	}
	if err := p.checkOutputFolder("selected/sub/line"); err == nil {
		t.Fatal("запись прошла бы в соседний каталог")
	}
	if err := p.checkOutputFolder("new/sub/line"); err != nil {
		t.Fatal(err)
	}
}
