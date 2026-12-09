package dub

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestMenuWrapKeepsSelectionAndColumns(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	name := "Название игры которое занимает несколько строк"
	m := dashboard{ctx: context.Background(), width: 76, height: 22, library: library{games: []gameEntry{{name: name, profile: &profile{}}, {name: "Другая игра", profile: &profile{}}}}}
	var left []string
	for _, row := range m.menuLines() {
		a, _, ok := strings.Cut(row, "  │  ")
		if !ok || ansi.StringWidth(row) > m.bodyWidth() {
			t.Fatal(row)
		}
		left = append(left, strings.TrimSpace(a))
	}
	text := strings.Join(left, " ")
	if !strings.Contains(text, "› "+name) || strings.Count(text, "›") != 1 || strings.Contains(text, "…") {
		t.Fatal(text)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.game != 1 {
		t.Fatal(m.game)
	}
	m.Update(tea.WindowSizeMsg{Width: 34, Height: 23})
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	view := m.View()
	if !strings.Contains(view, "несколько строк") || !strings.Contains(view, "› Название") {
		t.Fatal(view)
	}
}
func TestListWrapFitsSelectedPath(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	path := "каталог/оченьдлинныйфайлбезпробелов.wav"
	rows := listPage([]string{"Директории"}, 50, 49, 15, 4, func(i int) string {
		if i == 49 {
			return path
		}
		return "соседний пункт"
	})
	var selected []string
	found := false
	for _, r := range rows {
		if ansi.StringWidth(r) > 15 {
			t.Fatal(r)
		}
		if strings.HasPrefix(r, "› ") {
			found = true
		}
		if found {
			selected = append(selected, strings.TrimSpace(strings.TrimPrefix(r, "› ")))
		}
	}
	if strings.Join(selected, "") != path || len(rows) > 4 {
		t.Fatal(rows)
	}
}
