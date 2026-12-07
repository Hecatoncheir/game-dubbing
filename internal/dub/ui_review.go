package dub

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const reviewLabel = "Требуют прослушивания"
const previewStage = "review-preview"
const acceptStage = "review-accept"

type reviewMenu struct {
	p                          *profile
	rows                       []reviewItem
	index                      int
	waiting, insert            bool
	source, subtitle, prepared string
	take                       *reviewTake
	draft                      []rune
	cursor                     int
}

type reviewLoaded struct {
	menu *reviewMenu
	rows []reviewItem
	err  error
}
type playerDone struct{ err error }

func (m *dashboard) openReview() tea.Cmd {
	p := m.current().profile
	v := &reviewMenu{p: p, waiting: true}
	m.review, m.page, m.scroll, m.notice, m.failed = v, reviewPage, 0, "", false
	return func() tea.Msg { rows, err := p.reviewItems(m.ctx); return reviewLoaded{v, rows, err} }
}

func (v *reviewMenu) readLine() error {
	item := v.rows[v.index]
	id, p := item.line.ID, v.p
	var err error
	v.take, err = p.candidate(item)
	if err != nil {
		return err
	}
	v.source, err = p.sourceText(id)
	if err != nil {
		return err
	}
	v.subtitle = p.references.Russian(id, v.source)
	v.prepared, err = readTextFile(p.file(p.Paths.DubText, id+".txt"))
	return err
}

func (m *dashboard) reviewLines() []string {
	v := m.review
	if v == nil || v.waiting {
		return []string{"Загружаю список прослушивания…"}
	}
	header := paint(accent, reviewLabel)
	if m.page == reviewPage {
		rows := []string{fmt.Sprintf("%s · %d", header, len(v.rows))}
		if len(v.rows) == 0 {
			return append(rows, "Список прослушивания пуст.")
		}
		n := max(1, m.bodyHeight()-1)
		start := max(0, v.index-n+1)
		for i := start; i < min(len(v.rows), start+n); i++ {
			r := v.rows[i]
			rows = append(rows, option(fmt.Sprintf("%s · %s  %s", clean(r.line.Character), clean(r.line.ID), reviewReason(r.speed, r.delivery, r.timing)), i == v.index))
		}
		return rows
	}
	if len(v.rows) == 0 {
		return []string{header}
	}
	r := v.rows[v.index]
	if m.page == reviewEditPage {
		left := string(v.draft[:v.cursor])
		left = ansi.TruncateLeft(left, max(0, ansi.StringWidth(left)-m.bodyWidth()+3), "…")
		mode := "ОБЫЧНЫЙ"
		if v.insert {
			mode = "ВСТАВКА"
		}
		return []string{paint(accent, "Текст пробного дубля · "+mode), "Поставьте + перед ударной гласной, например зам+ок.", "", left + paint(accent, "▏") + string(v.draft[v.cursor:])}
	}
	rows := []string{fmt.Sprintf("%s · %s", clean(r.line.Character), clean(r.line.ID))}
	rows = append(rows, strings.Split(ansi.Wrap(reviewReason(r.speed, r.delivery, r.timing), m.bodyWidth(), " "), "\n")...)
	for _, row := range [][2]string{{"Оригинал", v.source}, {"Официальный субтитр", v.subtitle}, {"Текст дубляжа", v.prepared}} {
		if row[1] != "" {
			rows = append(rows, strings.Split(ansi.Wrap(row[0]+" · "+clean(row[1]), m.bodyWidth(), " "), "\n")...)
		}
	}
	rows = append(rows, "", "1  Слушать оригинал", "2  Слушать готовый дубль", "O  Использовать оригинал", "i / E  Исправить текст и записать пробу", "K  Оставить готовый дубль и снять отметку")
	if r.delivery == unclearSpeech {
		rows = append(rows, "W  Записать пробу шёпотом")
	}
	if v.take != nil {
		label := "Проба"
		if v.take.Delivery == whisperedSpeech {
			label = "Проба шёпотом"
		}
		rows = append(rows, strings.Split(ansi.Wrap(fmt.Sprintf("%s · %.2f× · %s", label, v.take.Speed, clean(v.take.Spoken)), m.bodyWidth(), " "), "\n")...)
		rows = append(rows, "3  Слушать пробный дубль", "A  Принять пробный дубль")
	}
	return rows
}

func (m *dashboard) reviewKey(key string) tea.Cmd {
	v := m.review
	switch key {
	case "q", "й", "ctrl+c":
		return tea.Quit
	case "esc", "left":
		m.scroll, m.notice = 0, ""
		if m.page == reviewLinePage {
			m.page = reviewPage
		} else {
			m.page, m.review = stagesPage, nil
		}
		return nil
	}
	if v == nil || v.waiting || len(v.rows) == 0 {
		return nil
	}
	if m.page == reviewPage {
		switch key {
		case "enter", "right":
			if err := v.readLine(); err != nil {
				m.notice, m.failed = err.Error(), true
				return nil
			}
			m.page, m.scroll, m.notice, m.failed = reviewLinePage, 0, "", false
		}
		return nil
	}
	item := v.rows[v.index]
	switch key {
	case "1":
		return m.playReview(v.p.file(v.p.Paths.Original, item.line.ID+".wav"))
	case "2":
		return m.playReview(v.p.file(v.p.Paths.Translate, item.line.ID+".wav"))
	case "3":
		if v.take != nil {
			return m.playReview(v.p.reviewPath(item.line.ID, v.take.Audio+".wav"))
		}
	case "i", "ш", "a", "ф", "e", "E", "у", "У":
		text := v.prepared
		if v.take != nil {
			text = v.take.Text
		}
		v.draft = []rune(text)
		v.cursor = len(v.draft)
		v.insert = true
		m.page, m.scroll, m.notice = reviewEditPage, 0, ""
	case "A", "Ф":
		if v.take != nil {
			return m.confirmTake(item, signature(v.take))
		}
	case "W", "Ц":
		if item.delivery == unclearSpeech {
			return m.startPreview(item, v.prepared, true)
		}
	case "K", "Л":
		return m.confirmTake(item, "")
	case "O", "Щ":
		return m.confirmTake(item, originalChoice)
	}
	return nil
}

func (m *dashboard) playReview(path string) tea.Cmd {
	player, err := exec.LookPath("ffplay")
	if err != nil {
		m.notice, m.failed = "Для прослушивания установите ffplay из комплекта FFmpeg.", true
		return nil
	}
	cmd := exec.CommandContext(m.ctx, player, "-nodisp", "-autoexit", "-loglevel", "error", "-i", path)
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return playerDone{err} })
}

func (m *dashboard) confirmTake(item reviewItem, choice string) tea.Cmd {
	root := m.review.p.root
	label := "Сохранение выбора"
	if choice == originalChoice {
		label = "Копирование оригинала"
	}
	return m.startLive(label, acceptStage, nil, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return acceptReview(root, item, choice)
	})
}

func (m *dashboard) editTake(msg tea.KeyMsg) tea.Cmd {
	v := m.review
	if !v.insert && msg.Type != tea.KeyEnter && msg.Type != tea.KeyCtrlC {
		if msg.Type == tea.KeyEsc || msg.String() == "q" {
			m.page = reviewLinePage
		} else {
			v.normalKey(msg)
		}
		return nil
	}
	switch msg.Type {
	case tea.KeyEsc:
		v.insert = false
		v.cursor = max(0, v.cursor-1)
	case tea.KeyCtrlC:
		return tea.Quit
	case tea.KeyLeft:
		v.cursor = max(0, v.cursor-1)
	case tea.KeyRight:
		v.cursor = min(len(v.draft), v.cursor+1)
	case tea.KeyHome, tea.KeyCtrlA:
		v.cursor = 0
	case tea.KeyEnd, tea.KeyCtrlE:
		v.cursor = len(v.draft)
	case tea.KeyCtrlU:
		v.draft = slices.Delete(v.draft, 0, v.cursor)
		v.cursor = 0
	case tea.KeyDelete:
		if v.cursor < len(v.draft) {
			v.draft = slices.Delete(v.draft, v.cursor, v.cursor+1)
		}
	case tea.KeyBackspace:
		if v.cursor > 0 {
			v.cursor--
			v.draft = slices.Delete(v.draft, v.cursor, v.cursor+1)
		}
	case tea.KeySpace, tea.KeyRunes:
		text := msg.Runes
		if msg.Type == tea.KeySpace {
			text = []rune(" ")
		}
		text = []rune(clean(string(text)))
		v.draft = slices.Insert(v.draft, v.cursor, text...)
		v.cursor += len(text)
	case tea.KeyEnter:
		text := strings.TrimSpace(string(v.draft))
		if text == "" {
			m.notice, m.failed = "Введите текст реплики.", true
			return nil
		}
		m.page = reviewLinePage
		return m.startPreview(v.rows[v.index], text, false)
	}
	return nil
}

func (m *dashboard) startPreview(item reviewItem, text string, whisper bool) tea.Cmd {
	root := m.review.p.root
	run := func() tea.Cmd {
		return m.startLive("Запись пробного дубля", previewStage, nil, func(ctx context.Context) error { return prepareReview(ctx, root, item, text, whisper) })
	}
	scope := fitAudio | speech | accents | m.review.p.adapterNeeds(item.line.Character)
	if missing := m.env.missing(scope); len(missing) > 0 {
		m.offer(missing)
		if m.page == installPage {
			m.installScope = scope
			m.pendingPreview = run
		}
		return nil
	}
	return run()
}
