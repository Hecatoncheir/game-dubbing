package dub

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	accent  = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	muted   = lipgloss.NewStyle().Faint(true)
	warning = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
)

func paint(s lipgloss.Style, text string) string {
	if _, off := os.LookupEnv("NO_COLOR"); off {
		return text
	}
	return s.Render(text)
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, ansi.Strip(s))
}

func meter(label string, n, total int) string {
	const cells = 10
	filled, percent := 0, 0
	if total > 0 {
		filled = n * cells / total
		percent = n * 100 / total
	}
	return fmt.Sprintf("%-9s %s%s  %d/%d  %d%%", label, paint(accent, strings.Repeat("━", filled)), paint(muted, strings.Repeat("─", cells-filled)), n, total, percent)
}

func archiveLabel(s string) string {
	switch s {
	case "ready":
		return "готов"
	case "partial":
		return "собран с частью озвучки"
	case "blocked":
		return "ошибка сборки"
	default:
		return "ожидает сборки"
	}
}

func (p *profile) readyVoices() int {
	ready := 0
	for _, state := range p.Progress.Characters {
		if state == "ready" {
			ready++
		}
	}
	return ready
}

func profileMeters(p *profile) []string {
	s := p.Progress
	return []string{meter("Голоса", p.readyVoices(), len(s.Characters)), meter("Переводы", s.Translated, s.Total), meter("Текст дубляжа", s.Adapted, s.Total), meter("Озвучка", s.Dubbed, s.Total)}
}
func profileDetails(p *profile) []string {
	s := p.Progress
	lines := profileMeters(p)
	if p.treeOnly() {
		return []string{"Каталог установки · " + clean(p.Package.Tree), "Архив · " + archiveLabel(s.Archive)}
	}
	if len(p.Lines) == 0 {
		return append(lines, "Добавьте реплики в lines для сборки.")
	}
	archive := "Архив · " + archiveLabel(s.Archive)
	if s.archiveCurrent() {
		archive += " · " + clean(p.file(p.Paths.Dist, p.Package.Archive))
	}
	lines = append(lines, archive)
	for _, l := range p.Lines {
		if problem := s.Lines[l.ID].Problem; problem != "" {
			return append(lines, paint(warning, clean(l.ID+" · "+problem)))
		}
	}
	return lines
}

func (m *dashboard) bodyHeight() int { return max(1, m.height-6-len(m.resourceFooter())) }
func (m *dashboard) bodyWidth() int  { return max(1, min(108, m.width-4)) }
func (m *dashboard) menuLines() []string {
	if len(m.games) == 0 {
		rows := listPage([]string{paint(accent, "Игры"), ""}, 1, 0, m.bodyWidth(), m.bodyHeight(), func(int) string { return prepareLabel })
		return append(rows, wrapRows([]string{"", "Пока нет профилей игр. Нажмите Enter для поиска в Steam."}, m.bodyWidth())...)
	}
	g := m.current()
	var title string
	var items, details []string
	var selected int
	if m.page == gamesPage {
		title = "Игры"
		for _, g := range m.games {
			label := clean(g.name)
			if g.err != nil {
				label += " · ошибка"
			}
			items = append(items, label)
		}
		selected = m.game
		items = append(items, "Все игры", prepareLabel)
	} else {
		title = "Этап"
		selected = m.stage
		for _, s := range m.availableStages() {
			items = append(items, s.label)
		}
		selected = min(selected, len(items)-1)
	}
	switch {
	case m.page == gamesPage && m.game == m.prepareIndex():
		details = []string{paint(accent, "Подготовка из Steam"), "Оригиналы, субтитры и правила упаковки игры."}
	case g == nil:
		details = []string{paint(accent, "Все игры"), fmt.Sprintf("Профилей в Games/ · %d", len(m.games)), "Выбранный этап обработает игры по очереди."}
	case g.err != nil:
		details = []string{paint(warning, "Ошибка профиля"), clean(filepath.Join(g.root, "spec.yaml")), clean(g.err.Error())}
	default:
		details = []string{paint(accent, clean(g.name)), paint(muted, clean(g.root))}
		details = append(details, profileDetails(g.profile)...)
	}
	width := m.bodyWidth()
	left := width
	height := m.bodyHeight()
	if width >= 68 {
		left = min(width/3, 32)
		details = wrapRows(details, width-left-5)
	} else {
		details = wrapRows(details, width)
		selectedHeight := 1
		if len(items) > 0 {
			selectedHeight = len(optionRows(items[selected], true, left))
		}
		height = min(height, 1+max(selectedHeight, min(6, max(1, height-len(details)-2))))
	}
	menu := listPage([]string{paint(muted, title)}, len(items), selected, left, height, func(i int) string { return items[i] })
	if left == width {
		return append(append(menu, ""), details...)
	}
	height = max(len(menu), len(details))
	var result []string
	for i := 0; i < height; i++ {
		a, b := "", ""
		if i < len(menu) {
			a = menu[i]
		}
		if i < len(details) {
			b = details[i]
		}
		result = append(result, a+strings.Repeat(" ", left-ansi.StringWidth(a))+paint(muted, "  │  ")+b)
	}
	return result
}

func (m *dashboard) pageLines() []string {
	if m.showResources {
		return m.resourceDetails()
	}
	if m.live != nil {
		return m.live.lines(m.bodyWidth(), m.bodyHeight(), time.Now())
	}
	if m.loading {
		return m.startup.lines(m.bodyWidth(), m.bodyHeight(), time.Now())
	}
	switch m.page {
	case engineRemovePage:
		return m.engineRemoveLines()
	case enginePage:
		return listPage([]string{paint(accent, "Движок озвучки")}, len(engineChoices), m.engineIndex, m.bodyWidth(), m.bodyHeight(), func(i int) string {
			e := engineChoices[i]
			name := fmt.Sprintf("%d. %s", i+1, e)
			if e == omniVoice {
				name += " + LoRA"
			}
			if e == m.engine {
				name += "  ✓"
			}
			return name + " · " + m.engineStatus(e)
		})
	case preparePage:
		return m.steamLines()
	case upgradePage:
		return m.upgradeLines()
	case folderPage:
		return m.folderLines()
	case helpPage:
		return strings.Split(ansi.Wrap(strings.Join(vimHelp, "\n"), m.bodyWidth(), " "), "\n")
	case reviewLinePage:
		return wrapRows(m.reviewLines(), m.bodyWidth())
	case reviewPage, reviewEditPage:
		return m.reviewLines()
	case envPage:
		rows := []string{paint(accent, "Окружение")}
		if m.env == nil {
			return wrapRows(append(rows, "Enter или R — проверить выбранный движок."), m.bodyWidth())
		}
		// Недостающие компоненты идут первыми, чтобы предложение установки было видно сразу.
		for _, ready := range []bool{false, true} {
			for _, c := range m.env {
				if c.ready != ready {
					continue
				}
				mark := paint(accent, "✓")
				state := "готово"
				if !ready {
					mark = paint(warning, "○")
					state = "нужна подготовка"
				}
				rows = append(rows, fmt.Sprintf("%s %-32s  %s", mark, c.name, state))
			}
		}
		return wrapRows(rows, m.bodyWidth())
	case problemPage:
		rows := []string{paint(warning, "Не удалось продолжить"), ""}
		for _, line := range strings.Split(m.notice, "\n") {
			rows = append(rows, strings.Split(ansi.Wrap(clean(line), m.bodyWidth(), "/"), "\n")...)
		}
		return rows
	case installPage:
		rows := []string{paint(accent, "Подготовить окружение?"), "Будут выполнены следующие действия.", ""}
		for _, s := range m.steps {
			rows = append(rows, strings.Split(ansi.Wrap("• "+s.label, m.bodyWidth(), "/"), "\n")...)
		}
		if m.back == stagesPage || m.back == folderPage || m.back == upgradePage {
			rows = append(rows, "", "После проверки запустится выбранный этап.")
		}
		return wrapRows(rows, m.bodyWidth())
	default:
		return m.menuLines()
	}
}

func (m *dashboard) View() string {
	if m.width < 1 || m.height < 1 {
		return ""
	}
	if j := m.live; j != nil && j.quit && j.ended.IsZero() {
		return j.exitView(m.width, m.height, time.Now())
	}
	if m.height < 8 || m.width < 28 {
		if m.live != nil {
			return ansi.Truncate("Операция · Esc остановить", m.width, "…")
		}
		return ansi.Truncate("Увеличьте окно · Q выход", m.width, "…")
	}
	w := m.bodyWidth()
	line := func(s string) string { return "  " + ansi.Truncate(s, w, "…") }
	rule := line(paint(muted, strings.Repeat("─", w)))
	status := ""
	if m.live != nil {
		status = "  ·  ход операции"
	} else if !m.loading && m.env != nil {
		n := len(m.env.missing(everything))
		status = "  ·  окружение готово"
		if n > 0 {
			status = fmt.Sprintf("  ·  нужно подготовить: %d", n)
		}
	}
	device := m.engine.String() + " · " + m.device.String()
	if m.live == nil && (m.page == gamesPage || m.page == stagesPage || m.page == envPage) {
		device = m.engine.String() + " (T) · " + m.device.String() + " (D)"
	}
	rows := []string{line(paint(accent, "Озвучка игр") + " · " + device + paint(muted, status)), rule}
	body := m.pageLines()
	scroll := m.scroll
	if m.loading {
		scroll = 0
	}
	if m.showResources {
		scroll = m.resourceScroll
	}
	start := min(scroll, max(0, len(body)-m.bodyHeight()))
	for _, s := range body[start:min(len(body), start+m.bodyHeight())] {
		rows = append(rows, line(s))
	}
	footer := m.resourceFooter()
	for len(rows) < m.height-4-len(footer) {
		rows = append(rows, "")
	}
	for _, s := range footer {
		rows = append(rows, line(s))
	}
	note := m.notice
	if note == "" && !m.loading && len(m.env.missing(everything)) > 0 {
		note = "Откройте окружение (Tab), чтобы подготовить компоненты."
	}
	if m.page == problemPage || m.live != nil || m.showResources {
		note = ""
	}
	style := muted
	if m.failed {
		style = warning
	}
	rows = append(rows, line(paint(style, clean(note))), rule)
	keys := "↑↓ выбор   Enter открыть   Tab окружение   R обновить   Q выход"
	switch m.page {
	case stagesPage:
		keys = "↑↓ этап   Enter запустить   Esc назад   Tab окружение   Q выход"
	case envPage:
		keys = "↑↓ список   R проверить   Esc игры   Q выход"
		if m.env == nil {
			keys = "Enter проверить   Esc игры   Q выход"
		} else if len(m.env.missing(everything)) > 0 {
			keys = "Enter подготовить   " + keys
		}
	case problemPage:
		keys = "↑↓ прокрутка   Esc игры   Q выход"
	case installPage:
		keys = "Enter установить   Esc отменить   ↑↓ список"
	}
	if w < ansi.StringWidth(keys) {
		switch m.page {
		case gamesPage:
			keys = "↑↓ Enter выбор · Tab среда · Q выход"
		case stagesPage:
			keys = "↑↓ Enter запуск · Esc назад"
		case envPage:
			keys = "Enter подготовка · ↑↓ · Esc назад"
		case problemPage:
			keys = "↑↓ · Esc игры · Q выход"
		case installPage:
			keys = "Enter да · Esc отмена"
		}
	}
	switch m.page {
	case enginePage:
		keys = "↑↓ или j/k · Enter или цифра выбрать · X удалить · Esc назад"
		if w < 62 {
			keys = "↑↓ · Enter выбор · X удалить · Esc"
		}
	case engineRemovePage:
		keys = "1/2 отметить · Enter удалить · Esc отмена"
	case preparePage:
		keys = "↑↓ игра · Enter выбрать · R обновить · Esc назад"
	case upgradePage:
		keys = "↑↓ персонаж · Enter улучшить · Esc назад"
	case folderPage:
		keys = "Пробел отметить · → открыть · Enter выбрать · Esc выше"
		if len(m.folder.marked) > 0 {
			keys = "Пробел отметить · Enter озвучить · → открыть · Esc выше"
		}
	case reviewPage:
		keys = "↑↓ выбор · Enter реплика · Esc назад"
	case reviewLinePage:
		keys = "1/2/3 слушать · O использовать оригинал · E правка · ↑↓ прокрутка · Esc назад"
	case reviewEditPage:
		keys = "Enter записать пробу · Esc обычный режим"
		if m.review != nil && !m.review.insert {
			keys = "i/a ввод · h/l w/b 0/$ курсор · x удалить · Enter проба · Esc назад"
		}
	case helpPage:
		keys = "j/k прокрутка · ? / Esc назад"
	}
	if j := m.live; j != nil {
		keys = "Q закончить шаг и выйти   Esc остановить   Ctrl+C прервать и выйти"
		if !j.ended.IsZero() {
			keys = "Enter назад   Q выход"
			if j.err != nil && !j.stopping {
				keys = "Enter подробнее   Q выход"
			}
		}
	}
	if m.showResources {
		keys = "↑↓ список   M / Esc назад   Q выход"
	} else if len(footer) < 4 && m.page != reviewEditPage {
		keys = "M ресурсы  " + keys
	}
	if m.live == nil && !m.showResources && m.page != reviewEditPage && m.page != helpPage {
		keys = "? клавиши  " + keys
	}
	rows = append(rows, line(keys))
	return strings.Join(rows, "\n")
}
