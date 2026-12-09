package dub

import (
	"context"
	"fmt"
	"path/filepath"

	tea "github.com/charmbracelet/bubbletea"
)

type prepareMenu struct {
	prepareList
	index    int
	scanning bool
}
type preparedListMsg struct {
	menu *prepareMenu
	list prepareList
	err  error
}

func (m *dashboard) prepareIndex() int {
	if len(m.games) == 0 {
		return 0
	}
	return len(m.games) + 1
}
func (m *dashboard) browseSteam() tea.Cmd {
	v := &prepareMenu{scanning: true}
	m.steam = v
	m.page = preparePage
	m.scroll = 0
	ctx := m.ctx
	return func() tea.Msg { l, err := availablePreparations(ctx); return preparedListMsg{v, l, err} }
}

func (m *dashboard) openSteam() tea.Cmd {
	v := m.steam
	if v == nil || v.scanning || len(v.Games) == 0 {
		return nil
	}
	g := v.Games[v.index]
	root := filepath.Join("Games", g.recipe.Profile)
	for i, existing := range m.games {
		if existing.root == root {
			if existing.err != nil {
				m.problem(existing.err)
				return nil
			}
			m.page, m.game, m.stage, m.scroll = stagesPage, i, 0, 0
			return nil
		}
	}
	m.preparedRoot = root
	return m.startLive(prepareLabel+" · "+g.Name, "prepare", nil, func(ctx context.Context) error { return g.prepare(ctx, "Games") })
}

func (m *dashboard) steamLines() []string {
	out := []string{paint(accent, prepareLabel)}
	if m.steam == nil || m.steam.scanning {
		return append(out, "Ищу установленные игры в библиотеках Steam…")
	}
	v := m.steam
	if len(v.Libraries) == 0 {
		out = append(out, "Библиотеки Steam не найдены.", "Можно указать путь в GAME_DUBBING_STEAM_ROOT.")
	}
	for _, lib := range v.Libraries {
		out = append(out, paint(muted, clean(lib)))
	}
	if len(v.Games) == 0 {
		out = append(out, "Поддерживаемые установленные игры не найдены.")
	}
	out = listPage(out, len(v.Games), v.index, m.bodyWidth(), max(1, m.bodyHeight()-3), func(i int) string {
		g := v.Games[i]
		label := clean(g.Name)
		for _, existing := range m.games {
			if existing.root == filepath.Join("Games", g.recipe.Profile) {
				label += " · профиль уже существует"
				break
			}
		}
		return label
	})
	if len(v.Games) > 0 {
		g := v.Games[v.index]
		out = append(out, "", clean(g.Dir), fmt.Sprintf("Профиль · %s", clean(filepath.Join("Games", g.recipe.Profile))))
		if g.recipe.Format == "external" {
			h, _, _ := g.recipe.helperSource()
			name := h.File
			if name == "" {
				name = h.URL
			}
			out = append(out, "Внешний обработчик · "+clean(name))
		}
	}
	for _, note := range v.Notes {
		out = append(out, paint(warning, clean(note)))
	}
	return wrapRows(out, m.bodyWidth())
}

func (m *dashboard) finishPreparation() {
	for i, g := range m.games {
		if g.root == m.preparedRoot && g.err == nil {
			m.page, m.game, m.stage, m.scroll = stagesPage, i, 0, 0
			m.notice = "Профиль готов. Можно запускать полную сборку."
			break
		}
	}
	m.preparedRoot = ""
}
