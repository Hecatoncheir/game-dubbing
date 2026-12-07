package dub

import (
	"context"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"slices"
)

func (m *dashboard) upgradeNames() []string {
	g := m.current()
	if g == nil || g.profile == nil {
		return nil
	}
	var names []string
	for n, s := range g.profile.adapters {
		if s.AdapterSHA != "" && s.Clips < maxCosyClips {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

func (m *dashboard) startUpgrade() tea.Cmd {
	names := m.upgradeNames()
	if len(names) == 0 {
		m.notice = "Все готовые LoRA уже достигли предела выборки"
		return nil
	}
	if m.env == nil {
		m.notice = "Сначала повторите проверку окружения"
		return nil
	}
	if missing := m.env.missing(training | asr); len(missing) > 0 {
		m.offer(missing)
		return nil
	}
	g := m.current()
	root := g.root
	actor := ""
	label := g.name + " · Улучшение LoRA"
	if m.upgradeIndex > 0 {
		actor = names[min(m.upgradeIndex, len(names))-1]
		label += " · " + actor
	}
	return m.startLive(label, improveStage, []gameEntry{*g}, func(ctx context.Context) error { return improveGame(ctx, root, actor) })
}

func (m *dashboard) upgradeLines() []string {
	names := m.upgradeNames()
	if len(names) == 0 {
		return []string{"Готовых LoRA с выборкой меньше 800 пока нет."}
	}
	lines := []string{paint(accent, "Улучшить LoRA"), paint(muted, "Действующий голос заменится, если новый получит меньшую ошибку на тех же контрольных репликах.")}
	visible := max(1, m.bodyHeight()-len(lines))
	start := max(0, m.upgradeIndex-visible+1)
	for i := start; i < min(len(names)+1, start+visible); i++ {
		label := fmt.Sprintf("Все готовые персонажи · %d", len(names))
		if i > 0 {
			n := names[i-1]
			label = fmt.Sprintf("%s · %d записей", clean(n), m.current().profile.adapters[n].Clips)
		}
		lines = append(lines, option(label, i == m.upgradeIndex))
	}
	return lines
}
