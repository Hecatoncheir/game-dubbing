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

func TestEngineRemovalAndReinstallSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "cache"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	p := newProfile(t.TempDir())
	p.Characters = map[string]character{"hero": {Fingerprint: "hero/fingerprint.json"}}
	key := strings.Repeat("a", 64)
	cosy := filepath.Join(home, ".cache", "dispatch-dub", "cosyvoice3-0.5b-2512")
	file := func(path string) string {
		t.Helper()
		if err := atomicWrite(path, []byte("test")); err != nil {
			t.Fatal(err)
		}
		return path
	}
	preserved := []string{
		file(filepath.Join(cosy, "dnsmos.onnx")), file(filepath.Join(cosy, "weights", "campplus.onnx")),
		file(p.file(p.Paths.Characters, "hero/fingerprint.json")), file(p.file(p.Paths.Characters, "hero/omnivoice/"+key+".safetensors")),
		file(p.file(p.Paths.Characters, "hero/cosyvoice3/my-recording.wav")), file(p.file(p.Paths.Translate, "line.wav")),
	}
	removed := []string{file(filepath.Join(cosy, "weights", "flow.pt")), file(p.file(p.Paths.Characters, "hero/cosyvoice3/"+key+".safetensors"))}
	m := &dashboard{ctx: context.Background(), engine: omniVoice, device: models.CPU, library: library{games: []gameEntry{{root: p.root, profile: p}}}, send: func(tea.Msg) {}}
	keypress := func(key string) tea.Cmd {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		return cmd
	}
	cmd := keypress("T")
	m.Update(cmd())
	m.engineIndex = slices.Index(engineChoices[:], cosyVoice)
	if s := m.engineStatus(cosyVoice); !strings.Contains(s, "частично") || !strings.Contains(s, "LoRA: 1") {
		t.Fatal(s)
	}
	keypress("x")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.page != enginePage {
		t.Fatal(m.page)
	}
	for _, path := range removed {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	keypress("x")
	keypress("2")
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	result := cmd().(tea.BatchMsg)[1]().(jobResult)
	if result.err != nil {
		t.Fatal(result.err)
	}
	m.live.cancel()
	m.live = nil
	for _, path := range removed {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal(path, err)
		}
	}
	for _, path := range preserved {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	m.Update(m.inspectEngines()())
	if s := m.engineStatus(cosyVoice); s != "не установлен" {
		t.Fatal(s)
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.engine != cosyVoice || m.live == nil || m.live.operation != "install" {
		t.Fatal("не запущена установка выбранного движка")
	}
	m.live.cancel()
}

func TestQwenCleanupPreservesNeighbours(t *testing.T) {
	p := newProfile(t.TempDir())
	key := strings.Repeat("a", 64)
	current := p.file(p.Paths.Characters, "hero")
	legacy := p.file(legacyLoRA, "hero")
	for _, dir := range []string{current, legacy} {
		if err := atomicWrite(filepath.Join(dir, key+".gguf"), []byte("веса")); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(current, "state.json")
	if err := atomicWrite(state, []byte(`{"other":true}`)); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "actor")
	if err := atomicWrite(filepath.Join(outside, key+".gguf"), []byte("другие веса")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, p.file(p.Paths.Characters, "link")); err != nil {
		t.Skip(err)
	}
	got, err := profileAdapters(p, qwenTTS, true)
	if err != nil || got.weights != 2 {
		t.Fatal(got, err)
	}
	for _, path := range []string{state, filepath.Join(outside, key+".gguf")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQuickEngineChoiceWaitsForInventory(t *testing.T) {
	m := &dashboard{ctx: context.Background(), engine: fishS2, device: models.CPU}
	key := func(k string) tea.Cmd {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		return cmd
	}
	key("T")
	if cmd := key("2"); cmd != nil || m.pendingEngine == nil || m.live != nil {
		t.Fatal("не нужно запускать полную проверку до результата просмотра файлов")
	}
	old := m.inventory
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	key("T")
	m.Update(old)
	if m.inventoryReady || m.pendingEngine != nil || m.engine != fishS2 {
		t.Fatal("применён результат закрытого меню")
	}
	key("2")
	m.inventory.items[omniVoice] = engineDisk{files: true, ready: true}
	_, cmd := m.Update(m.inventory)
	if cmd != nil || m.engine != omniVoice || m.live != nil {
		t.Fatal("для установленного движка запущена установка")
	}
}
