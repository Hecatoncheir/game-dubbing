package dub

import (
	"context"
	"fmt"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *dashboard) upgradeNames() []string {
	g := m.current()
	if g == nil || g.profile == nil {
		return nil
	}
	var names []string
	for n, s := range g.profile.adapters {
		if s.AdapterSHA != "" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

func (m *dashboard) startUpgrade() tea.Cmd {
	names := m.upgradeNames()
	if len(names) == 0 {
		m.notice = "В профиле пока нет готовых LoRA"
		return nil
	}
	g := m.current()
	actor := ""
	label := g.name + " · Улучшение LoRA"
	if m.upgradeIndex > 0 {
		actor = names[min(m.upgradeIndex, len(names))-1]
		label += " · " + actor
		names = []string{actor}
	}
	if !slices.ContainsFunc(names, g.profile.needsCosyUpgrade) {
		m.notice = "Повторная проверка этих LoRA не требуется"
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
	root := g.root
	return m.startLive(label, improveStage, []gameEntry{*g}, func(ctx context.Context) error { return improveGame(ctx, root, actor) })
}

func (m *dashboard) upgradeLines() []string {
	names := m.upgradeNames()
	if len(names) == 0 {
		return []string{"В профиле пока нет готовых LoRA."}
	}
	lines := []string{paint(accent, "Улучшить LoRA"), paint(muted, "Действующий голос заменится, если новый получит меньшую ошибку на тех же контрольных репликах.")}
	visible := max(1, m.bodyHeight()-len(lines))
	start := max(0, m.upgradeIndex-visible+1)
	for i := start; i < min(len(names)+1, start+visible); i++ {
		label := fmt.Sprintf("Все готовые персонажи · %d", len(names))
		if i > 0 {
			n := names[i-1]
			p := m.current().profile
			s := p.adapters[n]
			label = fmt.Sprintf("%s · %d записей", clean(n), s.Clips)
			switch {
			case s.Clips >= maxCosyClips:
				label += " · достигнут предел выборки"
			case p.cosyChecked(n):
				label += " · проверена · " + clean(s.Check.Result)
			case s.Check != nil:
				label += " · требуется проверка изменений"
			}
		}
		lines = append(lines, option(label, i == m.upgradeIndex))
	}
	return lines
}
