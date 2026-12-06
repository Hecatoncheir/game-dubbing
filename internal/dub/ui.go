package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/dispatch"
	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"
)

type gameEntry struct {
	root, name string
	profile    *profile
	err        error
}

type library struct {
	games []gameEntry
	env   environment
	err   error
}

func scanLibrary(ctx context.Context) tea.Msg {
	var l library
	entries, err := os.ReadDir("Games")
	if err != nil && !os.IsNotExist(err) {
		l.err = err
	}
	for _, d := range entries {
		if !d.IsDir() {
			continue
		}
		g := gameEntry{root: filepath.Join("Games", d.Name()), name: d.Name()}
		g.profile, g.err = readProfile(g.root, "status")
		if g.err == nil {
			if err := g.profile.inspect(ctx); err != nil {
				return library{err: err}
			}
			g.name = g.profile.Game
		}
		l.games = append(l.games, g)
		if ctx.Err() != nil {
			return library{err: ctx.Err()}
		}
	}
	l.env, err = environmentStatus(ctx)
	if err == nil {
		err = checkReadingNeeds(ctx, l.games, l.env)
	}
	for _, g := range l.games {
		if g.profile != nil && g.profile.Subtitles != nil {
			_, e := dispatch.RepakPath()
			l.env = append(l.env, requirement{"repak · архивы Dispatch", pakReader, e == nil, "repak"})
			break
		}
	}
	l.err = errors.Join(l.err, err)
	return l
}

type gameStage struct{ id, label string }

var stages = []gameStage{
	{"build", "Полная сборка"}, {"characters", "Подготовить голоса"}, {"text", "Подготовить переводы"}, {"adapt", "Подготовить текст для дубляжа"}, {"render", "Озвучить реплики"}, {"pack", "Собрать архив"},
}

func (m *dashboard) availableStages() []gameStage {
	g := m.current()
	if g == nil || g.profile == nil {
		return stages[:1]
	}
	items := stages
	if len(g.profile.Lines) == 0 {
		items = stages[1:2]
		if len(g.profile.Characters) == 0 {
			items = nil
		}
	}
	if g.profile.Subtitles == nil {
		return items
	}
	return append(items[:len(items):len(items)], gameStage{"subtitles", "Извлечь официальные субтитры"})
}

type screen int

const (
	gamesPage screen = iota
	stagesPage
	envPage
	installPage
	problemPage
)

type dashboard struct {
	ctx    context.Context
	device models.Device
	library
	page, back          screen
	game, stage, scroll int
	width, height       int
	loading             bool
	notice              string
	failed              bool
	recheckNeeds        needs
	steps               []installStep
	send                func(tea.Msg)
	live                *liveJob
	resume              *runProgress
	resources           *resourceSample
	resourceRead        sync.Mutex
	showResources       bool
	resourceScroll      int
}

func interactiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("TERM") != "dumb"
}

func runUI(ctx context.Context) error {
	if !interactiveTerminal() {
		return fmt.Errorf("для меню нужен интерактивный терминал. Используйте doctor для проверки или build для сборки всех игр")
	}
	ctx, cancel := context.WithCancel(ctx)
	m := &dashboard{ctx: ctx, device: models.DeviceFrom(ctx), loading: true}
	defer func() {
		cancel()
		// Дожидаемся завершения запущенного nvidia-smi перед выходом из меню.
		m.resourceRead.Lock()
		m.resourceRead.Unlock()
	}()
	program := tea.NewProgram(m, tea.WithContext(ctx), tea.WithAltScreen(), tea.WithoutSignalHandler())
	m.send = program.Send
	_, err := program.Run()
	if j := m.live; j != nil {
		j.cancel()
		// Внешний сигнал может завершить меню до сохранения состояния обработчиком.
		j.once.Do(func() {})
		if j.workErr != nil && !activity.Canceled(j.workErr) {
			return j.workErr
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (m *dashboard) Init() tea.Cmd { return tea.Batch(m.scan(), m.measureResources()) }
func (m *dashboard) scan() tea.Cmd {
	m.loading = true
	ctx := models.WithDevice(m.ctx, m.device)
	return func() tea.Msg { return scanLibrary(ctx) }
}

type jobResult struct {
	label string
	err   error
}

func (m *dashboard) current() *gameEntry {
	if m.game >= len(m.games) {
		return nil
	}
	return &m.games[m.game]
}
func (m *dashboard) requirements(stage string) needs {
	if g := m.current(); g != nil {
		if g.profile == nil {
			return 0
		}
		return needed(g.profile, stage)
	}
	var n needs
	for _, g := range m.games {
		if g.profile != nil {
			n |= needed(g.profile, "build")
		}
	}
	if n&pakReader != 0 {
		return pakReader
	}
	return n
}

func (m *dashboard) problem(err error) {
	m.resume = nil
	m.notice = err.Error()
	m.failed = true
	m.page, m.scroll = problemPage, 0
}

func (m *dashboard) offer(missing environment) {
	m.resume = nil
	steps, err := installPlan(missing)
	if err != nil {
		m.problem(err)
		return
	}
	m.steps = steps
	m.back, m.page = m.page, installPage
	m.scroll = 0
}

func (m *dashboard) start() tea.Cmd {
	if m.env == nil {
		m.notice = "Сначала повторите проверку окружения"
		m.failed = true
		return nil
	}
	s := m.availableStages()[m.stage]
	scope := m.requirements(s.id)
	if missing := m.env.missing(scope); len(missing) > 0 {
		m.offer(missing)
		return nil
	}
	games := m.games
	label := "Полная сборка всех игр"
	if g := m.current(); g != nil {
		games = []gameEntry{*g}
		label = g.name + " · " + s.label
	}
	if scope == pakReader && s.id != "subtitles" {
		m.recheckNeeds = pakReader
		return m.startLive(label, s.id, games, func(ctx context.Context) error {
			for _, g := range games {
				if g.profile != nil && needed(g.profile, s.id) == pakReader {
					if err := processGame(ctx, g.root, missingSubtitleStage, ""); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}
	if g := m.current(); g != nil {
		root := g.root
		return m.startLive(label, s.id, games, func(ctx context.Context) error { return processGame(ctx, root, s.id, "") })
	}
	return m.startLive(label, s.id, games, func(ctx context.Context) error { return runAllGames(ctx, "Games") })
}

func (m *dashboard) open() tea.Cmd {
	if m.loading {
		return nil
	}
	switch m.page {
	case gamesPage:
		if len(m.games) == 0 {
			return nil
		}
		g := m.current()
		if g != nil && g.err != nil {
			m.problem(fmt.Errorf("%s: %w", filepath.Join(g.root, "spec.yaml"), g.err))
			return nil
		}
		m.page, m.stage, m.scroll = stagesPage, 0, 0
	case stagesPage:
		return m.start()
	case envPage:
		if missing := m.env.missing(everything); len(missing) > 0 {
			m.offer(missing)
		}
	case installPage:
		steps := m.steps
		m.page = m.back
		m.recheckNeeds = everything
		if m.page == stagesPage {
			m.recheckNeeds = m.requirements(m.availableStages()[m.stage].id)
		}
		return m.startLive("Подготовка окружения", "install", nil, func(ctx context.Context) error { return runInstall(ctx, steps) })
	}
	return nil
}

func (m *dashboard) move(delta int) {
	if m.loading {
		return
	}
	switch m.page {
	case gamesPage:
		m.game = max(0, min(m.game+delta, len(m.games)))
	case stagesPage:
		m.stage = max(0, min(m.stage+delta, len(m.availableStages())-1))
	default:
		m.scroll = max(0, min(m.scroll+delta, max(0, len(m.pageLines())-m.bodyHeight())))
	}
}

func (m *dashboard) selectAfterRefresh(l library) {
	// Сохраняем выбранный профиль при обновлении списка.
	old := m.current()
	all := old == nil && len(m.games) > 0
	m.library, m.loading = l, false
	m.game = 0
	if old != nil {
		for i, g := range m.games {
			if g.root == old.root {
				m.game = i
				break
			}
		}
	}
	if all {
		m.game = len(m.games)
	}
	if m.page == stagesPage {
		g := m.current()
		if len(m.games) == 0 || old != nil && (g == nil || g.root != old.root || g.err != nil) {
			m.page = gamesPage
		}
		if m.page == stagesPage {
			m.stage = max(0, min(m.stage, len(m.availableStages())-1))
		}
	}
}

func (m *dashboard) afterScan(msg library) tea.Cmd {
	m.selectAfterRefresh(msg)
	if msg.err != nil {
		m.recheckNeeds = 0
		m.problem(msg.err)
		return nil
	}
	if scope := m.recheckNeeds; scope != 0 {
		m.recheckNeeds = 0
		if pending := m.env.missing(scope); len(pending) > 0 {
			var names []string
			for _, c := range pending {
				names = append(names, c.name)
			}
			m.problem(fmt.Errorf("требуют подготовки: %s", strings.Join(names, ", ")))
		} else if m.page == stagesPage {
			return m.start()
		}
	}
	return nil
}

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case resourceTick:
		return m, m.measureResources()
	case resourceSample:
		m.resources = &msg
		return m, nextResourceTick()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case library:
		return m, m.afterScan(msg)
	case activity.Event:
		if m.live != nil {
			m.live.update(msg, time.Now())
		}
	case terminalRequest:
		return m, tea.ExecProcess(msg.cmd, func(err error) tea.Msg {
			msg.result <- err
			return nil
		})
	case liveTick:
		if msg.job == m.live && m.live.ended.IsZero() {
			return m, m.live.tick()
		}
	case jobResult:
		j := m.live
		if j == nil {
			return m, nil
		}
		j.ended, j.err = time.Now(), msg.err
		j.cancel()
		if msg.err != nil && !activity.Canceled(msg.err) {
			j.stopping, j.quit = false, false
		}
		if j.quit {
			return m, tea.Quit
		}
		if j.stopping || msg.err != nil {
			m.recheckNeeds = 0
		} else if m.recheckNeeds != 0 {
			if j.stage != installStage {
				m.resume = j.runProgress
				m.resume.ended = time.Time{}
			}
			m.notice, m.live = msg.label+" · готово", nil
		}
		return m, m.scan()
	case tea.KeyMsg:
		key := msg.String()
		if key == "m" || key == "ь" {
			m.showResources = !m.showResources
			m.resourceScroll = 0
			return m, nil
		}
		if m.showResources {
			switch key {
			case "esc", "left", "enter":
				m.showResources = false
			case "up", "k":
				m.resourceScroll = max(0, m.resourceScroll-1)
			case "down", "j":
				m.resourceScroll = min(m.resourceScroll+1, max(0, len(m.resourceDetails())-m.bodyHeight()))
			case "q", "й", "ctrl+c":
				m.showResources = false
				if m.live != nil {
					return m, m.liveKey(key)
				}
				return m, tea.Quit
			}
			return m, nil
		}
		if m.live != nil {
			return m, m.liveKey(msg.String())
		}
		if m.loading && m.resume != nil {
			switch msg.String() {
			case "q", "й", "ctrl+c":
				return m, tea.Quit
			case "esc":
				m.resume, m.recheckNeeds = nil, 0
				m.notice = "Операция остановлена"
			}
			return m, nil
		}
		switch msg.String() {
		case "q", "й", "ctrl+c":
			return m, tea.Quit
		case "esc", "left":
			if m.page == installPage {
				m.page = m.back
			} else {
				m.page = gamesPage
			}
			m.scroll = 0
		case "g", "G", "п", "П":
			if !m.loading && (m.page == gamesPage || m.page == stagesPage || m.page == envPage) {
				if m.device == models.GPU {
					m.device = models.CPU
				} else {
					m.device = models.GPU
				}
				m.notice, m.failed = "", false
				return m, m.scan()
			}
		case "r", "к":
			if !m.loading && m.page != installPage {
				m.notice = ""
				m.failed = false
				if m.page == problemPage {
					m.page = gamesPage
				}
				return m, m.scan()
			}
		case "e", "у", "tab":
			if m.page != installPage {
				if m.page == envPage {
					m.page = gamesPage
				} else {
					m.page = envPage
				}
				m.scroll = 0
			}
		case "up", "k":
			m.move(-1)
		case "down", "j":
			m.move(1)
		case "enter":
			return m, m.open()
		}
	}
	return m, nil
}

func doctor(ctx context.Context) error {
	env, err := environmentStatus(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Готовность окружения · %s\n", models.DeviceFrom(ctx))
	printEnvironment(os.Stdout, env)
	if path := activity.JournalPath(ctx); path != "" {
		fmt.Println("Журнал:", path)
	}
	info := readValue("/proc/meminfo")
	if err := checkRAM(ctx, info, true); err != nil {
		return err
	}
	ram := ramUsage(info)
	fmt.Printf("ОЗУ · %s · %s\n", capacityLabel(ram), ramReserveLabel(ram))
	if models.DeviceFrom(ctx) == models.GPU {
		cards, err := nvidiaReadings(ctx)
		if err != nil {
			return fmt.Errorf("проверка видеопамяти: %w", err)
		}
		for _, card := range cards {
			if card.memory.total == 0 {
				return fmt.Errorf("%s: нет показаний видеопамяти", card.name)
			}
			if _, err := desktopReserve(); err != nil {
				return err
			}
			fmt.Printf("%s · %s · %s\n", card.name, capacityLabel(card.memory), reserveLabel(card.memory))
		}
	}
	if n := len(env.missing(everything)); n != 0 {
		return fmt.Errorf("требуют подготовки: %d. Откройте меню и выберите «Окружение»", n)
	}
	return nil
}

const cliHelp = `Русская озвучка игр

  go run main.go                            Открыть меню игр и проверить окружение
  go run main.go doctor                     Проверить программы, модели и сервер Ollama
  go run main.go build                      Собрать все игры без меню
  go run main.go game Games/Dispatch        Собрать одну игру
  go run main.go game Games/Dispatch --stage status
                                            Показать готовность профиля
  go run main.go вход.wav выход.wav --text "Русская реплика"

Перед командой можно указать --device gpu (по умолчанию) или --device cpu.
В меню клавиша G переключает устройство для последующих операций.

Этапы команды game: status, subtitles, characters, text, adapt, render, pack, build.
Сборка программы: go build
`

func commandHelp(args []string) bool {
	return len(args) == 1 && (args[0] == "--help" || args[0] == "-h")
}
func noArgs(command string, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("у команды %s нет параметров: %s", command, strings.Join(args, " "))
	}
	return nil
}
