package dub

import (
	"slices"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

var vimHelp = []string{
	"Клавиши меню",
	"j / k, ↓ / ↑      Следующая / предыдущая строка",
	"h / l, ← / →      Назад / открыть выбранный пункт",
	"gg / G            Начало / конец списка",
	"Ctrl+D / Ctrl+U   На пол-экрана вниз / вверх",
	"T                 Открыть список движков озвучки. Enter или цифра выбирает движок, X открывает удаление",
	"D                 Выбрать устройство озвучки в меню игры, этапов или окружения",
	"M                 Показать или скрыть ресурсы",
	"Enter             Открыть или подтвердить действие",
	"Пробел            Отметить директорию для озвучки. Enter запускает все отмеченные",
	"U                 При озвучке директорий переключить использование готовых дублей",
	"Esc               Назад. Во время операции — остановить с сохранением",
	"Q                 Закончить текущий шаг и выйти. Повторно — прервать",
	"Ctrl+C            Прервать операцию и выйти",
	"",
	"Проверка реплики",
	"1 / 2 / 3         Слушать оригинал / текущий дубль / пробу",
	"i                 Редактировать текст пробного дубля",
	"A / K             Принять пробу / оставить текущую запись",
	"O                 Использовать оригинал для выбранной реплики",
	"",
	"Редактор открывается в режиме вставки. Esc включает обычный режим.",
	"h / l, w / b      По символам, к началу следующего / предыдущего слова",
	"0 / $             Начало / конец строки",
	"i / a, I / A      Вставка до / после курсора, в начале / конце строки",
	"x                 Удалить символ под курсором",
	"Enter             Записать пробу. Esc в обычном режиме — назад к реплике",
}

func (m *dashboard) listCursor() (*int, int) {
	if m.showResources {
		return &m.resourceScroll, max(0, len(m.resourceDetails())-m.bodyHeight())
	}
	switch m.page {
	case enginePage:
		return &m.engineIndex, len(engineChoices) - 1
	case gamesPage:
		return &m.game, m.prepareIndex()
	case preparePage:
		if m.steam != nil {
			return &m.steam.index, max(0, len(m.steam.Games)-1)
		}
	case stagesPage:
		return &m.stage, max(0, len(m.availableStages())-1)
	case upgradePage:
		return &m.upgradeIndex, len(m.upgradeNames())
	case folderPage:
		return &m.folder.index, len(m.folder.tree.dirs[m.folder.dir].children)
	case reviewPage:
		if m.review != nil {
			return &m.review.index, max(0, len(m.review.rows)-1)
		}
	}
	return &m.scroll, max(0, len(m.pageLines())-m.bodyHeight())
}

func (m *dashboard) navigate(key string) bool {
	second := m.waitG
	m.waitG = false
	if !m.showResources && (m.live != nil || m.loading) {
		return false
	}
	switch key {
	case "g", "п":
		if !second {
			m.waitG = true
			return true
		}
		key = "gg"
	case "G", "П", "gg", "пп", "down", "up", "j", "k", "о", "л", "ctrl+d", "ctrl+u", "home", "end":
	default:
		return false
	}
	pos, last := m.listCursor()
	switch key {
	case "gg", "пп", "home":
		*pos = 0
	case "G", "П", "end":
		*pos = last
	case "down", "j", "о":
		*pos = min(last, *pos+1)
	case "up", "k", "л":
		*pos = max(0, *pos-1)
	case "ctrl+d":
		*pos = min(last, *pos+max(1, m.bodyHeight()/2))
	case "ctrl+u":
		*pos = max(0, *pos-max(1, m.bodyHeight()/2))
	}
	return true
}

func wordClass(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || unicode.IsMark(r):
		return 1
	default:
		return 2
	}
}

func (v *reviewMenu) normalKey(msg tea.KeyMsg) {
	if msg.Paste {
		return
	}
	last := max(0, len(v.draft)-1)
	switch msg.String() {
	case "left", "h", "р":
		v.cursor = max(0, v.cursor-1)
	case "right", "l", "д":
		v.cursor = min(last, v.cursor+1)
	case "home", "0":
		v.cursor = 0
	case "end", "$":
		v.cursor = last
	case "w", "ц":
		if v.cursor >= last {
			return
		}
		c := wordClass(v.draft[v.cursor])
		for v.cursor < last && wordClass(v.draft[v.cursor]) == c {
			v.cursor++
		}
		for v.cursor < last && unicode.IsSpace(v.draft[v.cursor]) {
			v.cursor++
		}
	case "b", "и":
		v.cursor = max(0, v.cursor-1)
		for v.cursor > 0 && unicode.IsSpace(v.draft[v.cursor]) {
			v.cursor--
		}
		for v.cursor > 0 && wordClass(v.draft[v.cursor]) == wordClass(v.draft[v.cursor-1]) {
			v.cursor--
		}
	case "x", "ч", "delete":
		if len(v.draft) > 0 {
			v.draft = slices.Delete(v.draft, v.cursor, v.cursor+1)
			v.cursor = min(v.cursor, max(0, len(v.draft)-1))
		}
	case "i", "ш":
		v.insert = true
	case "a", "ф":
		v.insert = true
		v.cursor = min(len(v.draft), v.cursor+1)
	case "I", "Ш":
		v.insert = true
		v.cursor = 0
	case "A", "Ф":
		v.insert = true
		v.cursor = len(v.draft)
	}
}
