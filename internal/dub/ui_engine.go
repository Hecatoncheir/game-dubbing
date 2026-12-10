package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
)

type engineDisk struct {
	files, ready     bool
	weights, records int
	err              error
}

type engineInventory struct {
	items [engineCount]engineDisk
}

func (m *dashboard) inspectEngines() tea.Cmd {
	if m.inventoryCancel != nil {
		m.inventoryCancel()
	}
	ctx, cancel := context.WithCancel(m.selection())
	m.inventoryCancel = cancel
	games := m.games
	auto := m.defaultDevice || m.device == models.CosyAuto
	token := new(engineInventory)
	m.inventory = token
	m.inventoryReady = false
	return func() tea.Msg {
		for _, engine := range engineChoices {
			if ctx.Err() != nil {
				break
			}
			selected := withEngine(models.CheckFilePresence(ctx), engine)
			if auto {
				selected = models.WithDevice(selected, engine.defaultDevice())
			}
			item := &token.items[engine]
			item.files, item.err = models.HasEngineFiles(engine.id())
			if item.files {
				item.ready = len(ttsRequirements(selected).missing(speech|training)) == 0
				if engine == sileroTTS {
					item.ready = item.ready && models.VoiceConversionPresent()
				}
			}
			for _, g := range games {
				if g.profile == nil {
					continue
				}
				found, err := profileAdapters(g.profile, engine, false)
				if err != nil {
					item.err = err
					break
				}
				item.weights += found.weights
				item.records += len(found.paths)
			}
		}
		return token
	}
}

func (m *dashboard) chooseEngine() tea.Cmd {
	engine := engineChoices[m.engineIndex]
	if !m.inventoryReady {
		m.pendingEngine = &engine
		m.notice = "Проверяю установку · " + engine.String()
		return nil
	}
	m.closeEngineMenu(true)
	if m.inventory.items[engine].ready {
		return nil
	}
	return m.startLive("Подготовка движка · "+engine.String(), "install", nil, func(ctx context.Context) error {
		env, err := environmentStatus(ctx)
		if err != nil {
			return err
		}
		steps, err := installPlan(env.missing(speech | training))
		if err != nil {
			return err
		}
		return runInstall(ctx, steps)
	})
}

var curatedAdapterFile = regexp.MustCompile(`^[a-f0-9]{64}\.(safetensors|corpus\.json)$`)

// У Qwen старого формата веса и отпечаток лежат рядом. Удаляем только файлы
// адаптера, включая старое расположение до переноса в characters.
type adapterListing struct {
	weights int
	paths   []string
}

func profileAdapters(p *profile, engine ttsEngine, remove bool) (adapterListing, error) {
	var list adapterListing
	if !engine.supportsLoRA() {
		return list, nil
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		return list, err
	}
	defer root.Close()
	dirs := []string{p.Paths.Characters}
	if engine == qwenTTS {
		dirs = append(dirs, legacyLoRA)
	}
	fingerprints := make(map[string]bool)
	for _, c := range p.Characters {
		fingerprints[filepath.Join(p.Paths.Characters, c.Fingerprint)] = true
	}
	for _, base := range dirs {
		chars, err := fs.ReadDir(root.FS(), filepath.ToSlash(base))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return list, err
		}
		for _, char := range chars {
			if !char.IsDir() {
				continue
			}
			dir := filepath.Join(base, char.Name())
			if engine.curatedLoRA() {
				dir = filepath.Join(dir, engine.id())
			}
			if err := list.characterFiles(root, dir, engine, fingerprints); err != nil {
				return list, err
			}
		}
	}
	if remove {
		for _, path := range list.paths {
			if err := root.Remove(path); err != nil {
				return list, err
			}
		}
	}
	return list, nil
}

func (list *adapterListing) characterFiles(root *os.Root, dir string, engine ttsEngine, protected map[string]bool) error {
	info, err := root.Lstat(dir)
	if os.IsNotExist(err) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(dir))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		if !entry.Type().IsRegular() || protected[path] {
			continue
		}
		match := adapterFilename.MatchString(name)
		if engine.curatedLoRA() {
			match = curatedAdapterFile.MatchString(name)
		}
		if name == "state.json" {
			// Старый Qwen хранит состояние прямо возле других файлов персонажа.
			data, err := root.ReadFile(path)
			if err != nil {
				return err
			}
			var state adapterState
			match = json.Unmarshal(data, &state) == nil && adapterFilename.MatchString(state.Input+".gguf")
		}
		if match {
			list.paths = append(list.paths, path)
			if strings.HasSuffix(name, ".gguf") || strings.HasSuffix(name, ".safetensors") {
				list.weights++
			}
		}
	}
	return nil
}

func (m *dashboard) removeEngine() tea.Cmd {
	engine := engineChoices[m.engineIndex]
	games := m.games
	files, adapters := m.removeFiles, m.removeAdapters
	m.page = enginePage
	m.inventoryReady = false
	return m.startLive("Удаление · "+engine.String(), "remove-engine", nil, func(ctx context.Context) error {
		return removeEngineData(ctx, games, engine, files, adapters)
	})
}

func removeEngineData(ctx context.Context, games []gameEntry, engine ttsEngine, files, adapters bool) error {
	lease, err := models.EngineLease(engine.id(), true)
	if err != nil {
		return err
	}
	defer lease.Close()
	for _, g := range games {
		if g.profile == nil {
			if adapters && g.err != nil {
				return g.err
			}
			continue
		}
		lock, err := openProfileLock(g.root)
		if err != nil {
			return fmt.Errorf("%s: %w", g.name, err)
		}
		defer lock.Close()
	}
	if files {
		if err := models.RemoveEngineFiles(ctx, engine.id()); err != nil {
			return err
		}
	}
	if adapters {
		for _, g := range games {
			if err := ctx.Err(); err != nil {
				return err
			}
			if g.profile == nil {
				continue
			}
			if _, err := profileAdapters(g.profile, engine, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *dashboard) engineRemoveKey(key string) tea.Cmd {
	switch key {
	case "esc", "left", "q", "й":
		m.page = enginePage
	case "1":
		m.removeFiles = !m.removeFiles
	case "2":
		if engineChoices[m.engineIndex].supportsLoRA() {
			m.removeAdapters = !m.removeAdapters
		}
	case "enter":
		if m.removeFiles || m.removeAdapters {
			return m.removeEngine()
		}
	}
	return nil
}

func (m *dashboard) engineRemoveLines() []string {
	box := func(on bool) string {
		if on {
			return "[×]"
		}
		return "[ ]"
	}
	lines := []string{paint(accent, "Удаление · "+engineChoices[m.engineIndex].String()),
		"Клавишами 1 и 2 отметьте файлы для удаления.", "",
		"1  " + box(m.removeFiles) + "  Модель и её окружения CPU/GPU"}
	if engineChoices[m.engineIndex].supportsLoRA() {
		lines = append(lines, "2  "+box(m.removeAdapters)+"  LoRA и сведения об обучении во всех профилях Games")
	}
	lines = append(lines, "", "Общие компоненты, отпечатки голосов и готовые WAV сохранятся. Для восстановления удалённых LoRA потребуется обучение.")
	return wrapRows(lines, m.bodyWidth())
}

func (m *dashboard) engineStatus(e ttsEngine) string {
	if !m.inventoryReady {
		return "проверяю файлы…"
	}
	info := m.inventory.items[e]
	if info.err != nil {
		return "ошибка проверки · " + info.err.Error()
	}
	label := "не установлен"
	switch {
	case info.ready:
		label = "установлен"
	case info.files:
		label = "установлен частично"
	}
	if info.weights > 0 {
		label += fmt.Sprintf(" · LoRA: %d", info.weights)
	}
	return label
}
