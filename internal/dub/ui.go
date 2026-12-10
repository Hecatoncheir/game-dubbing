package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	entries = slices.DeleteFunc(entries, func(d os.DirEntry) bool { return !profileDirectory(d) })
	// По одному этапу на профиль и один на окружение. Внутри идут замеры по репликам и файлам.
	total := float64(len(entries) + 1)
	for i, d := range entries {
		profileCtx := activity.CheckRange(ctx, d.Name(), float64(i)/total, float64(i+1)/total)
		activity.CheckPoint(profileCtx, "Чтение spec.yaml", 0)
		g := gameEntry{root: filepath.Join("Games", d.Name()), name: d.Name()}
		g.profile, g.err = readProfile(g.root, "status")
		if g.err == nil {
			if err := g.profile.inspect(activity.CheckRange(profileCtx, "Проверка реплик", 0.05, 0.8)); err != nil {
				return library{err: err}
			}
			g.name = g.profile.Game
			g.err = g.profile.collectCorpora(activity.CheckRange(profileCtx, "Образцы голосов и LoRA", 0.8, 1), inspectForMenu)
		}
		l.games = append(l.games, g)
		if ctx.Err() != nil {
			return library{err: ctx.Err()}
		}
	}
	envCtx := activity.CheckRange(ctx, "Окружение", float64(len(entries))/total, 1)
	l.env, err = environmentStatus(envCtx)
	activity.CheckPoint(envCtx, "Завершение проверки", 0.99)
	if err == nil && len(l.env.missing(chat)) > 0 {
		for _, g := range l.games {
			if g.profile != nil {
				g.profile.needsReading = g.profile.hasUnreadableLine(ctx)
			}
		}
		err = ctx.Err()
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

func (m *dashboard) selectEngine(engine ttsEngine) {
	if m.engine == engine {
		return
	}
	current := ""
	if m.page == stagesPage {
		if items := m.availableStages(); m.stage < len(items) {
			current = items[m.stage].id
		}
	}
	m.engine = engine
	m.env = nil
	if m.defaultDevice || m.device == models.CosyAuto {
		m.defaultDevice = true
		m.device = m.engine.defaultDevice()
	}
	if current != "" {
		if (current == "lora" || current == improveStage) && !m.engine.supportsLoRA() {
			current = "characters"
		}
		m.stage = max(0, slices.IndexFunc(m.availableStages(), func(s gameStage) bool { return s.id == current }))
	}
}

func (m *dashboard) closeEngineMenu(confirm bool) {
	if m.pendingEngine != nil {
		m.notice = ""
	}
	m.pendingEngine = nil
	if m.inventoryCancel != nil {
		m.inventoryCancel()
		m.inventoryCancel = nil
	}
	m.page, m.scroll = m.engineBack, m.engineBackScroll
	if confirm {
		m.selectEngine(engineChoices[m.engineIndex])
		m.notice, m.failed = "Движок озвучки · "+m.engine.String(), false
	}
}

type gameStage struct{ id, label string }

var stressAction = gameStage{"stress", "Расставить ударения"}

var stages = []gameStage{
	{"build", "Полная сборка"},
	{"characters", "Подготовить голоса"},
	{"lora", "Подготовить LoRA персонажей"},
	{"text", "Подготовить переводы"},
	{"adapt", "Подготовить текст для дубляжа"},
	{"render", "Озвучить реплики"},
	{folderStage, "Озвучить директорию"},
	{redubFolderStage, "Переозвучить директорию"},
	{"pack", "Собрать архив"},
	{"review", reviewLabel},
	stressAction,
}

func (m *dashboard) availableStages() []gameStage {
	g := m.current()
	if g == nil {
		return []gameStage{stages[0], stressAction}
	}
	if g.profile == nil {
		return stages[:1]
	}
	if g.profile.treeOnly() {
		return []gameStage{{"pack", "Собрать архив"}}
	}
	items := stages
	if len(g.profile.Lines) == 0 {
		items = stages[1:2]
		if len(g.profile.Characters) == 0 {
			items = nil
		}
	}
	if !m.engine.supportsLoRA() {
		items = slices.DeleteFunc(slices.Clone(items), func(s gameStage) bool { return s.id == "lora" })
	}
	if m.engine.curatedLoRA() && len(g.profile.Lines) > 0 {
		items = append(items[:len(items):len(items)], gameStage{improveStage, "Улучшить готовую LoRA"})
	}
	if g.profile.Subtitles == nil {
		return items
	}
	return append(items[:len(items):len(items)], gameStage{"subtitles", "Извлечь субтитры из игры"})
}

type screen int

const (
	gamesPage screen = iota
	stagesPage
	envPage
	installPage
	problemPage
	reviewPage
	reviewLinePage
	reviewEditPage
	helpPage
	folderPage
	upgradePage
	preparePage
	enginePage
	engineRemovePage
)

type dashboard struct {
	ctx                                         context.Context
	device                                      models.Device
	defaultDevice                               bool
	engine                                      ttsEngine
	engineIndex, engineBackScroll               int
	engineBack                                  screen
	inventory                                   *engineInventory
	pendingEngine                               *ttsEngine
	inventoryCancel                             context.CancelFunc
	inventoryReady, removeFiles, removeAdapters bool
	startupPrompt                               bool
	installScope                                needs
	pendingPreview                              func() tea.Cmd
	library
	page, back          screen
	game, stage, scroll int
	upgradeIndex        int
	width, height       int
	loading             bool
	startup             scanProgress
	notice              string
	failed              bool
	recheckNeeds        needs
	pendingStage        string
	steps               []installStep
	send                func(tea.Msg)
	live                *liveJob
	resume              *runProgress
	resources           *resourceSample
	resourceRead        sync.Mutex
	steam               *prepareMenu
	preparedRoot        string
	folder              *folderMenu
	estimate            *folderEstimateRequest
	review              *reviewMenu
	helpBack            screen
	waitG               bool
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
	m := &dashboard{ctx: ctx, device: models.DeviceFrom(ctx), defaultDevice: !models.DeviceIsExplicit(ctx),
		engine: engineFrom(ctx), startupPrompt: true, loading: true}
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
	ctx := m.selection()
	m.startup = scanProgress{started: time.Now(), scanUpdate: scanUpdate{detail: "Поиск игр"}}
	send := m.send
	return func() tea.Msg {
		if send != nil {
			var last time.Time
			var previous string
			ctx = activity.ObserveChecks(ctx, func(label string, fraction float64) {
				now := time.Now()
				if label != previous || now.Sub(last) >= 100*time.Millisecond {
					send(scanUpdate{label, fraction, now})
					last, previous = now, label
				}
			})
		}
		return scanLibrary(ctx)
	}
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
			n |= needed(g.profile, stage)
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
	m.pendingPreview = nil
	m.installScope = 0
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
	s := m.availableStages()[m.stage]
	if s.id == improveStage {
		m.page = upgradePage
		m.upgradeIndex, m.scroll = 0, 0
		return nil
	}
	if s.id == folderStage {
		m.browseFolders(missingWAV)
		return nil
	}
	if s.id == redubFolderStage {
		m.browseFolders(allPrepared)
		return nil
	}
	if s.id == "review" {
		return m.openReview()
	}
	if m.env == nil {
		m.notice = "Сначала повторите проверку окружения"
		m.failed = true
		return nil
	}
	scope := m.requirements(s.id)
	if missing := m.env.missing(scope); len(missing) > 0 {
		m.offer(missing)
		return nil
	}
	games := m.games
	label := "Все игры · " + s.label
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
	return m.startLive(label, s.id, games, func(ctx context.Context) error { return runAllGames(ctx, "Games", s.id) })
}

func (m *dashboard) open() tea.Cmd {
	if m.loading {
		return nil
	}
	switch m.page {
	case preparePage:
		return m.openSteam()
	case gamesPage:
		if m.game == m.prepareIndex() {
			return m.browseSteam()
		}
		g := m.current()
		if g != nil && g.err != nil {
			m.problem(fmt.Errorf("%s: %w", filepath.Join(g.root, "spec.yaml"), g.err))
			return nil
		}
		m.page, m.stage, m.scroll = stagesPage, 0, 0
	case stagesPage:
		items := m.availableStages()
		if m.stage >= len(items) {
			return nil
		}
		if m.env == nil {
			m.pendingStage = items[m.stage].id
			return m.scan()
		}
		return m.start()
	case upgradePage:
		return m.startUpgrade()
	case folderPage:
		if len(m.folder.marked) > 0 {
			return m.startFolder()
		}
		return m.openFolder()
	case envPage:
		if m.env == nil {
			return m.scan()
		}
		if missing := m.env.missing(everything); len(missing) > 0 {
			m.offer(missing)
		}
	case installPage:
		steps := m.steps
		m.page = m.back
		m.recheckNeeds = m.installScope
		if m.recheckNeeds == 0 {
			m.recheckNeeds = everything
		}
		m.installScope = 0
		if m.page == stagesPage {
			m.recheckNeeds = m.requirements(m.availableStages()[m.stage].id)
		} else if m.page == upgradePage {
			m.recheckNeeds = training | asr
		} else if m.page == folderPage {
			m.recheckNeeds = m.folderNeeds()
		}
		return m.startLive("Подготовка окружения", "install", nil, func(ctx context.Context) error { return runInstall(ctx, steps) })
	}
	return nil
}

func (m *dashboard) selectAfterRefresh(l library) {
	// Сохраняем выбранный профиль при обновлении списка.
	old := m.current()
	prepareSelected := m.page == gamesPage && len(m.games) > 0 && m.game == m.prepareIndex()
	all := old == nil && len(m.games) > 0 && !prepareSelected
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
	if prepareSelected {
		m.game = m.prepareIndex()
	}
	if m.page == upgradePage {
		if g := m.current(); g == nil || g.profile == nil || g.err != nil {
			m.page = gamesPage
		} else {
			m.upgradeIndex = min(m.upgradeIndex, len(m.upgradeNames()))
		}
	}
	if m.page == folderPage {
		m.refreshFolders()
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
	pending := m.pendingStage
	m.pendingStage = ""
	m.selectAfterRefresh(msg)
	if msg.err != nil {
		m.recheckNeeds = 0
		m.problem(msg.err)
		return nil
	}
	if m.preparedRoot != "" && m.live == nil {
		m.finishPreparation()
	}
	if pending != "" && m.page == stagesPage {
		if items := m.availableStages(); m.stage < len(items) && items[m.stage].id == pending {
			return m.start()
		}
	}
	if m.startupPrompt {
		m.startupPrompt = false
		scope := fitAudio | speech
		for _, g := range m.games {
			if g.profile != nil && g.err == nil {
				scope |= needed(g.profile, "build")
			}
		}
		if missing := m.env.missing(scope); len(missing) > 0 {
			m.offer(missing)
			m.installScope = scope
			return nil
		}
	}
	if scope := m.recheckNeeds; scope != 0 {
		m.recheckNeeds = 0
		if pending := m.env.missing(scope); len(pending) > 0 {
			var names []string
			for _, c := range pending {
				names = append(names, c.name)
			}
			m.problem(fmt.Errorf("требуют подготовки: %s", strings.Join(names, ", ")))
		} else if resume := m.pendingPreview; resume != nil && m.page == reviewLinePage {
			m.pendingPreview = nil
			return resume()
		} else if m.page == upgradePage {
			return m.startUpgrade()
		} else if m.page == folderPage {
			return m.startFolder()
		} else if m.page == stagesPage {
			return m.start()
		}
	}
	if m.page == enginePage {
		return m.inspectEngines()
	}
	return nil
}

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := m.handleMessage(msg)
	if estimate := m.syncFolderEstimate(); estimate != nil {
		cmd = tea.Batch(cmd, estimate)
	}
	return model, cmd
}

func (m *dashboard) handleMessage(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case preparedListMsg:
		if m.page == preparePage && msg.menu == m.steam {
			if msg.err != nil {
				m.problem(msg.err)
			} else {
				m.steam.prepareList = msg.list
				m.steam.scanning = false
			}
		}
		return m, nil
	case folderEstimateMsg:
		if req := m.estimate; req != nil && req == msg.request {
			req.checked, req.result, req.err = msg.checked, msg.result, msg.err
		}
	case resourceTick:
		return m, m.measureResources()
	case resourceSample:
		m.resources = &msg
		return m, nextResourceTick()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case playerDone:
		if msg.err != nil {
			m.notice, m.failed = msg.err.Error(), true
		}
	case reviewLoaded:
		if msg.menu == m.review {
			m.review.waiting, m.review.rows = false, msg.rows
			if msg.err != nil {
				m.problem(msg.err)
			}
		}
	case *engineInventory:
		if m.inventory == msg {
			m.inventoryReady = true
			if m.pendingEngine != nil && m.page == enginePage {
				m.engineIndex = slices.Index(engineChoices[:], *m.pendingEngine)
				return m, m.chooseEngine()
			}
		}
	case scanUpdate:
		if m.loading {
			m.startup.scanUpdate = msg
		}
	case library:
		return m, m.afterScan(msg)
	case activity.Event:
		if m.live != nil {
			m.live.update(msg, time.Now())
			if msg.Message == savingOnExit {
				m.live.saving = true
			}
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
		if j.operation == "remove-engine" && msg.err == nil {
			m.live, m.notice, m.failed = nil, msg.label+" · готово", false
			m.env = nil
		}
		if j.operation == "prepare" {
			if msg.err == nil && !j.stopping {
				m.live = nil
				return m, m.scan()
			}
			m.preparedRoot = ""
		}
		if j.operation == previewStage && m.review != nil {
			if msg.err == nil {
				m.review.take, j.err = m.review.p.candidate(m.review.rows[m.review.index])
			}
			return m, nil
		}
		if j.operation == acceptStage && msg.err == nil && m.review != nil {
			v := m.review
			v.rows = append(v.rows[:v.index], v.rows[v.index+1:]...)
			v.index = max(0, min(v.index, len(v.rows)-1))
			m.page, m.scroll = reviewPage, 0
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
		if j := m.live; j != nil && j.quit && j.ended.IsZero() {
			switch key {
			case "q", "Q", "й", "Й", "ctrl+c":
				return m, m.liveKey("q")
			}
			return m, nil
		}
		if m.live == nil && m.page == reviewEditPage {
			return m, m.editTake(msg)
		}
		if key == "?" && !m.showResources && m.live == nil && !m.loading {
			m.waitG = false
			if m.page == helpPage {
				m.page = m.helpBack
			} else {
				m.helpBack, m.page = m.page, helpPage
			}
			m.scroll = 0
			return m, nil
		}
		if m.navigate(key) {
			if m.page == enginePage {
				m.pendingEngine = nil
				m.notice = ""
			}
			return m, nil
		}
		switch key {
		case "Q", "Й":
			key = "q"
		case "M", "Ь":
			key = "m"
		case "R", "К":
			key = "r"
		case "h", "р":
			key = "left"
		case "l", "д":
			key = "right"
		}
		if key == "m" || key == "ь" {
			m.showResources = !m.showResources
			m.resourceScroll = 0
			return m, nil
		}
		if m.showResources {
			switch key {
			case "esc", "left", "enter":
				m.showResources = false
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
			return m, m.liveKey(key)
		}
		if m.page == reviewPage || m.page == reviewLinePage {
			return m, m.reviewKey(key)
		}
		if m.loading && (m.resume != nil || m.recheckNeeds != 0 || m.pendingStage != "") {
			switch key {
			case "q", "й", "ctrl+c":
				return m, tea.Quit
			case "esc":
				m.resume, m.recheckNeeds, m.pendingStage = nil, 0, ""
				m.notice = "Операция остановлена"
			}
			return m, nil
		}
		if m.page == engineRemovePage {
			if key == "ctrl+c" {
				return m, tea.Quit
			}
			return m, m.engineRemoveKey(key)
		}
		if m.page == enginePage {
			switch key {
			case "enter", "right":
				return m, m.chooseEngine()
			case "x", "X", "ч", "Ч", "delete":
				if m.inventoryReady {
					item := m.inventory.items[engineChoices[m.engineIndex]]
					if item.err != nil {
						m.problem(item.err)
						return m, nil
					}
					if item.files || item.records > 0 {
						m.page, m.scroll = engineRemovePage, 0
						m.removeFiles, m.removeAdapters = item.files, !item.files && item.records > 0
					} else {
						m.notice = "У движка нет установленных файлов и LoRA"
					}
				}
			case "esc", "left", "t", "T", "е", "Е":
				m.closeEngineMenu(false)
			case "q", "й", "ctrl+c":
				return m, tea.Quit
			default:
				if len(key) == 1 && key[0] >= '1' && int(key[0]-'1') < len(engineChoices) {
					m.engineIndex = int(key[0] - '1')
					return m, m.chooseEngine()
				}
			}
			return m, nil
		}
		if (key == "t" || key == "T" || key == "е" || key == "Е") && !m.loading && (m.page == gamesPage || m.page == stagesPage || m.page == envPage) {
			m.engineIndex = slices.Index(engineChoices[:], m.engine)
			m.engineBack, m.engineBackScroll = m.page, m.scroll
			m.page, m.scroll = enginePage, 0
			return m, m.inspectEngines()
		}
		switch key {
		case "q", "й", "ctrl+c":
			return m, tea.Quit
		case "esc", "left":
			if m.page == helpPage {
				m.page = m.helpBack
			} else if m.page == upgradePage {
				m.page = stagesPage
			} else if m.page == folderPage {
				m.parentFolder()
			} else if m.page == installPage {
				m.pendingPreview = nil
				m.page = m.back
			} else {
				m.page = gamesPage
			}
			m.scroll = 0
		case "d", "D", "в", "В":
			if !m.loading && (m.page == gamesPage || m.page == stagesPage || m.page == envPage) {
				m.defaultDevice = false
				switch m.device {
				case models.Hybrid:
					m.device = models.CPU
					if m.engine.curatedLoRA() {
						m.device = models.CosyAuto
					}
				case models.CosyAuto:
					m.device = models.CPU
				case models.CPU:
					m.device = models.GPU
				default:
					m.device = models.Hybrid
				}
				m.notice, m.failed = "", false
				return m, m.scan()
			}
		case "r", "к":
			if m.page == preparePage {
				return m, m.browseSteam()
			}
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
				if m.page == envPage && m.env == nil && !m.loading {
					return m, m.scan()
				}
			}
		case " ":
			if m.page == folderPage && !m.loading {
				m.toggleFolder()
			}
		case "u", "U", "г", "Г":
			if m.page == folderPage && !m.loading {
				m.folder.forceSynthesis = !m.folder.forceSynthesis
			}
		case "right":
			if m.page == folderPage && !m.loading && m.folder.index > 0 {
				return m, m.openFolder()
			}
			if m.page == gamesPage || m.page == stagesPage || m.page == upgradePage || m.page == preparePage {
				return m, m.open()
			}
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
	fmt.Printf("Готовность окружения · %s · %s\n", engineFrom(ctx), models.DeviceFrom(ctx))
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
	if models.DeviceFrom(ctx) != models.CPU {
		cards, err := nvidiaReadings(ctx)
		if err != nil && models.DeviceFrom(ctx) == models.GPU {
			return fmt.Errorf("проверка видеопамяти: %w", err)
		}
		for _, card := range cards {
			if card.memory.total == 0 {
				if models.DeviceFrom(ctx) != models.GPU {
					continue
				}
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

const cliHelp = `Озвучка игр

  go run main.go                            Открыть меню игр и проверить окружение
  go run main.go mcp [--games Games]        Запустить локальный MCP-сервер
  go run main.go doctor                     Проверить программы, модели и сервер Ollama
  go run main.go build                      Собрать все игры без меню
  go run main.go stress                     Расставить ударения в подготовленных текстах всех игр
  go run main.go game Games/Dispatch        Собрать одну игру
  go run main.go game Games/Dispatch --stage status
                                            Показать готовность профиля
  go run main.go вход.wav выход.wav --text "Русская реплика"

По умолчанию выбран OmniVoice + LoRA. При озвучке игры программа использует оригинальную реплику и готовую LoRA персонажа.
Если подходящих записей мало, OmniVoice озвучивает по образцу. Синтез идёт на GPU с переходом на CPU при нехватке видеопамяти.
Для Qwen3-TTS и Silero по умолчанию выбран гибридный режим с синтезом на CPU.
Перед командой можно указать --device cosy-auto, --device hybrid, --device cpu или --device gpu.
Перед командой можно указать --tts omnivoice, --tts fish-s2-pro, --tts spero-1, --tts voxcpm2, --tts cosyvoice3, --tts qwen3-tts, --tts silero, --tts mms-tts-rus или --tts piper.
MMS-TTS и Piper озвучивают на CPU готовыми голосами. Для отдельного WAV у Piper есть параметр --piper-voice.
В меню T открывает список движков. Enter подтверждает выбор, Esc возвращает назад. D переключает устройство. Клавиша ? открывает справку по управлению.

Для отдельного WAV --no-intonation оставляет только подгонку времени, --whisper включает шёпот,
а --transfer-pitch переносит мелодику оригинала. По умолчанию сохраняется мелодика синтезатора.
Этапы команды game: status, review, subtitles, characters, lora, lora-upgrade, text, stress, adapt, render, pack, build.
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
