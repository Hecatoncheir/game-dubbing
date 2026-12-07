package dub

import (
	"context"
	"fmt"
	"path"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
)

type folderMenu struct {
	root, dir string
	tree      *dubFolders
	index     int // Нулевая строка запускает озвучку текущей папки.
}

func (m *dashboard) browseFolders() {
	m.folder = &folderMenu{root: m.current().root, dir: "."}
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
	tree, err := g.profile.dubFolders()
	if err != nil {
		m.problem(err)
		return
	}
	if tree.dirs[f.dir] == nil {
		// После установки зависимостей нельзя автоматически запустить родительскую папку.
		m.recheckNeeds = 0
		m.notice = "Выбранная папка больше не существует"
		f.dir, f.index = ".", 0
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
	for _, l := range f.tree.lines(p, f.dir) {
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
	if f.tree.dirs[f.dir].count == 0 {
		m.notice, m.failed = "В папке нет подготовленных TXT для реплик профиля", true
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
	root, dir := g.root, f.dir
	label := g.name + " · Озвучка папки " + path.Join(g.profile.Paths.DubText, dir)
	return m.startLive(label, folderStage, []gameEntry{*g}, func(ctx context.Context) error {
		return renderFolder(ctx, root, dir)
	})
}

func (m *dashboard) folderLines() []string {
	f, p := m.folder, m.current().profile
	node := f.tree.dirs[f.dir]
	rows := []string{paint(accent, clean(path.Join(p.Paths.DubText, f.dir))+"/"),
		paint(muted, "Включая подпапки. Готовые WAV будут заменены."), ""}
	rows = rows[:min(len(rows), max(0, m.bodyHeight()-1))]
	visible := max(1, m.bodyHeight()-len(rows))
	start := max(0, f.index-visible+1)
	action := "Озвучить эту папку"
	if len(p.Progress.FolderRuns[f.dir]) > 0 {
		action = "Продолжить озвучку"
	}
	for i := start; i < min(len(node.children)+1, start+visible); i++ {
		title := fmt.Sprintf("%s · реплик: %d", action, node.count)
		if i > 0 {
			dir := node.children[i-1]
			title = fmt.Sprintf("%s/ · %d", clean(path.Base(dir)), f.tree.dirs[dir].count)
		}
		rows = append(rows, option(title, i == f.index))
	}
	return rows
}
