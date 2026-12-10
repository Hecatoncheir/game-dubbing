package dub

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type folderMenu struct {
	root, dir      string
	scope          folderScope
	tree           *dubFolders
	index          int      // Нулевая строка запускает озвучку.
	marked         []string // Пути по алфавиту, без вложенных директорий уже выбранного каталога.
	forceSynthesis bool
}

func (f *folderMenu) targets() []string {
	if len(f.marked) > 0 {
		return f.marked
	}
	return []string{f.dir}
}

func (f *folderMenu) emptyNotice() string {
	if f.scope == missingWAV {
		return "Нет подготовленных реплик, которым нужен WAV"
	}
	return "В директории нет подготовленных TXT для реплик профиля"
}

func (f *folderMenu) coveringFolder(dir string) string {
	for _, marked := range f.marked {
		if marked == dir || strings.HasPrefix(dir, marked+"/") {
			return marked
		}
	}
	return ""
}

func (m *dashboard) toggleFolder() {
	f := m.folder
	if f.index == 0 {
		return
	}
	dir := f.tree.dirs[f.dir].children[f.index-1]
	m.notice, m.failed = "", false
	if f.tree.dirs[dir].count == 0 {
		m.notice = f.emptyNotice()
		return
	}
	if i, ok := slices.BinarySearch(f.marked, dir); ok {
		f.marked = slices.Delete(f.marked, i, i+1)
		return
	}
	if parent := f.coveringFolder(dir); parent != "" {
		m.notice = "Уже отмечена родительская директория " + parent
		return
	}
	f.marked = slices.DeleteFunc(f.marked, func(child string) bool { return strings.HasPrefix(child, dir+"/") })
	f.marked = append(f.marked, dir)
	slices.Sort(f.marked)
}

func (m *dashboard) browseFolders(scope folderScope) {
	m.folder = &folderMenu{root: m.current().root, dir: ".", scope: scope, forceSynthesis: scope == allPrepared}
	m.page, m.scroll, m.notice, m.failed = folderPage, 0, "", false
	m.refreshFolders()
	if m.page == folderPage && len(m.folder.tree.dirs["."].children) > 0 {
		m.folder.index = 1
	}
}

func (m *dashboard) refreshFolders() {
	f, g := m.folder, m.current()
	if g == nil || g.profile == nil || g.err != nil || g.root != f.root {
		m.page, m.recheckNeeds = gamesPage, 0
		return
	}
	tree, err := g.profile.dubFolders(f.scope)
	if err != nil {
		m.problem(err)
		return
	}
	if tree.dirs[f.dir] == nil {
		// После установки зависимостей нельзя автоматически запустить родительскую директорию.
		m.recheckNeeds = 0
		m.notice = "Выбранная директория больше не существует"
		f.dir, f.index = ".", 0
	}
	before := len(f.marked)
	f.marked = slices.DeleteFunc(f.marked, func(dir string) bool {
		node := tree.dirs[dir]
		return node == nil || node.count == 0
	})
	if len(f.marked) != before {
		m.recheckNeeds = 0
		m.notice = "Выбор изменился: в одной из отмеченных директорий больше нет реплик для этой операции"
	}
	f.tree = tree
	f.index = min(f.index, len(tree.dirs[f.dir].children))
}

func (m *dashboard) parentFolder() {
	f := m.folder
	if f.dir == "." {
		m.page = stagesPage
		return
	}
	prev := f.dir
	f.dir = path.Dir(prev)
	f.index = 1 + slices.Index(f.tree.dirs[f.dir].children, prev)
	m.notice, m.failed = "", false
}

func (m *dashboard) openFolder() tea.Cmd {
	f := m.folder
	if f.index == 0 {
		return m.startFolder()
	}
	f.dir = f.tree.dirs[f.dir].children[f.index-1]
	f.index = 0
	m.notice, m.failed = "", false
	return nil
}

func (m *dashboard) folderNeeds() needs {
	p, f := m.current().profile, m.folder
	n := fitAudio | speech
	seen := map[string]bool{}
	for _, l := range f.tree.lines(p, f.targets()...) {
		if !l.Exact || p.Progress.Lines[l.ID].AccentText == "" {
			n |= accents
		}
		if !seen[l.Character] {
			seen[l.Character] = true
			n |= p.adapterNeeds(l.Character)
			if p.Progress.Characters[l.Character] != "ready" {
				n |= voices
			}
		}
	}
	return n
}

func (m *dashboard) startFolder() tea.Cmd {
	f, g := m.folder, m.current()
	dirs := slices.Clone(f.targets())
	if len(f.marked) == 0 && f.tree.dirs[f.dir].count == 0 {
		m.notice, m.failed = f.emptyNotice(), false
		return nil
	}
	if m.env == nil {
		m.notice, m.failed = "Сначала повторите проверку окружения", true
		return nil
	}
	if missing := m.env.missing(m.folderNeeds()); len(missing) > 0 {
		m.offer(missing)
		return nil
	}
	root := g.root
	reuse := !f.forceSynthesis
	stage, operation := folderStage, "Озвучка"
	if f.scope == allPrepared {
		stage, operation = redubFolderStage, "Переозвучка"
	}
	label := g.name + " · " + operation + " " + path.Join(g.profile.Paths.DubText, dirs[0])
	if len(dirs) > 1 {
		label = g.name + " · " + operation + " · " + strings.Join(dirs, ", ")
	}
	return m.startLive(label, stage, []gameEntry{*g}, func(ctx context.Context) error {
		return renderFolders(ctx, root, f.scope, reuse, dirs...)
	})
}

func (m *dashboard) folderLines() []string {
	f, p := m.folder, m.current().profile
	node := f.tree.dirs[f.dir]
	dirs := f.targets()
	total := 0
	var progress folderProgress
	for _, dir := range dirs {
		selected := f.tree.dirs[dir]
		total += selected.count
		progress.add(selected.progress)
	}
	hint := "Озвучить подготовленные реплики, для которых ещё нет готового WAV."
	verb, target := "Озвучить", "эту директорию"
	if f.scope == allPrepared {
		hint = "Повторно обработать все подготовленные реплики."
		verb = "Переозвучить"
	}
	if len(f.marked) > 0 {
		hint = fmt.Sprintf("Отмечено директорий: %d · реплик: %d", len(f.marked), total)
		target = "отмеченные директории"
	}
	action := verb + " " + target
	if f.scope == allPrepared && len(p.Progress.FolderRuns[folderRunKey(dirs)]) > 0 {
		action = "Продолжить переозвучку"
	}
	mode := "Совпадающие дубли: копировать · U переключить"
	if f.forceSynthesis {
		mode = "Новый синтез каждой реплики в очереди · U переключить"
	}
	rows := []string{paint(accent, clean(path.Join(p.Paths.DubText, f.dir))+"/"), paint(muted, hint), progress.label(), mode}
	rows = append(rows, m.estimate.lines(total, m.bodyWidth())...)
	return listPage(rows, len(node.children)+1, f.index, m.bodyWidth(), m.bodyHeight(), func(i int) string {
		title := fmt.Sprintf("%s · реплик: %d", action, total)
		if i > 0 {
			dir := node.children[i-1]
			mark := "[ ]"
			if f.coveringFolder(dir) != "" {
				mark = "[x]"
			}
			child := f.tree.dirs[dir]
			title = fmt.Sprintf("%s %s/ · %s · в очереди %d", mark, clean(path.Base(dir)), child.progress.label(), child.count)
		}
		return title
	})
}
