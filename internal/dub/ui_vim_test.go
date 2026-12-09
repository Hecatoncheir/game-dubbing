package dub

import (
	"context"
	"testing"

	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
)

func TestVimNavigationDoesNotStartJobs(t *testing.T) {
	m := &dashboard{ctx: context.Background(), height: 20, width: 90, library: library{games: make([]gameEntry, 25)}}
	key := func(s string) { m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}) }
	key("G")
	if m.game != m.prepareIndex() || m.device != models.Hybrid || m.loading {
		t.Fatal(m.game, m.device)
	}
	key("g")
	key("g")
	if m.game != 0 {
		t.Fatal(m.game)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.game != m.bodyHeight()/2 {
		t.Fatal(m.game)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlU})
	key("j")
	key("k")
	if m.game != 0 {
		t.Fatal(m.game)
	}
	key("l")
	if m.page != stagesPage {
		t.Fatal(m.page)
	}
	key("?")
	if m.page != helpPage {
		t.Fatal(m.page)
	}
	key("G")
	if m.scroll == 0 {
		t.Fatal("справка не прокручивается")
	}
	key("h")
	key("h")
	if m.page != gamesPage || m.live != nil {
		t.Fatal(m.page)
	}
	v := &reviewMenu{rows: make([]reviewItem, 12)}
	m.review, m.page = v, reviewPage
	key("G")
	if v.index != 11 {
		t.Fatal(v.index)
	}
	key("gg")
	key("j")
	if v.index != 1 {
		t.Fatal(v.index)
	}
	m.page = reviewLinePage
	key("k")
	if m.live != nil {
		t.Fatal("k подтвердило запись вместо прокрутки")
	}
}

func TestVimEditorWithRussianText(t *testing.T) {
	v := &reviewMenu{draft: []rune("Раз два три"), cursor: 11, insert: true}
	m := &dashboard{page: reviewEditPage, review: v}
	key := func(s string) { m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}) }
	esc := func() { m.Update(tea.KeyMsg{Type: tea.KeyEsc}) }
	esc()
	key("0")
	key("w")
	if v.cursor != 4 || v.insert {
		t.Fatal(v.cursor)
	}
	key("l")
	key("i")
	key("+")
	esc()
	if string(v.draft) != "Раз д+ва три" {
		t.Fatal(string(v.draft))
	}
	key("x")
	key("$")
	key("b")
	if string(v.draft) != "Раз два три" || v.cursor != 8 {
		t.Fatal(string(v.draft), v.cursor)
	}
	key("A")
	key("!")
	key("m")
	if m.showResources || string(v.draft) != "Раз два три!m" {
		t.Fatal(string(v.draft))
	}
	esc()
	key("x")
	esc()
	if m.page != reviewLinePage || m.live != nil {
		t.Fatal("отмена запустила синтез")
	}
}
