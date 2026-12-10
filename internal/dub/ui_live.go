package dub

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const voiceStage = "Голоса"
const packStage = "Архив"
const installStage = "Окружение"

var workStages = []string{activity.Subtitles, loraStage, voiceStage, textStage, accentStage, adaptStage, audioStage, packStage, installStage}

type workKey struct{ game, stage string }
type count struct{ done, total int }
type timingSample struct {
	units    int
	duration time.Duration
}

type runProgress struct {
	label, game, stage, item, action string
	names                            map[string]string
	plan                             map[workKey]count
	times                            map[string]timingSample
	started, itemStarted, ended      time.Time
	history                          []string
	part                             string
	partCount                        count
	selection                        *activity.LoRASelection
	firstCount                       int
	firstSample, lastSample          time.Time
}

func newRunProgress(label, stage string, games []gameEntry) *runProgress {
	r := &runProgress{label: label, started: time.Now(), action: "Проверка профилей", names: make(map[string]string), plan: make(map[workKey]count), times: make(map[string]timingSample)}
	for _, g := range games {
		p := g.profile
		if p == nil {
			continue
		}
		root := filepath.Clean(g.root)
		r.names[root] = g.name
		if stage == folderStage || stage == redubFolderStage || stage == improveStage {
			continue // Объём каждой стадии сообщит обработчик выбранной директории.
		}
		put := func(stage string, done, total int) { r.plan[workKey{root, stage}] = count{done, total} }
		if stage == "stress" {
			put(accentStage, p.lineCount(accentStage), p.Progress.Adapted)
			continue
		}
		if p.needsAdapters(stage) {
			put(loraStage, 0, len(p.Characters)-len(p.adapters))
		}
		if stage == "lora" {
			continue
		}
		if p.Subtitles != nil && stage != "characters" && stage != "pack" {
			missing, _ := p.missingSubtitles()
			if stage == "subtitles" {
				put(activity.Subtitles, 0, len(p.Subtitles.Episodes))
			} else if len(missing) > 0 {
				put(activity.Subtitles, 0, len(missing))
			}
		}
		if stage == "subtitles" {
			continue
		}
		if stage != "pack" {
			put(voiceStage, p.readyVoices(), len(p.Characters))
			if stage == "characters" {
				continue
			}
			put(textStage, p.Progress.Translated, len(p.Lines))
			if stage == "text" {
				continue
			}
			if n := p.lineCount(accentStage); n < p.Progress.Adapted && len(p.Progress.Lines) > 0 {
				put(accentStage, n, p.Progress.Adapted)
			}
			put(adaptStage, p.Progress.Adapted, len(p.Lines))
			if stage == "adapt" {
				continue
			}
			put(audioStage, p.Progress.Dubbed, len(p.Lines))
			if stage == "render" {
				continue
			}
		}
		total, ready := p.Package.workUnits(), 0
		if stage == "pack" {
			total = p.availablePackage().workUnits()
		}
		if (stage == "pack" && p.Progress.archiveCurrent()) || (p.Progress.Archive == "ready" && p.Progress.Pending == 0) {
			ready = total
		}
		put(packStage, ready, total)
	}
	return r
}

func (r *runProgress) note(message string) {
	message = ansi.Truncate(clean(message), 360, "…")
	if message == "" || message == r.action {
		return
	}
	r.action = message
	if len(r.history) == 8 {
		r.history = r.history[1:]
	}
	r.history = append(r.history, message)
}

func (r *runProgress) update(e activity.Event, now time.Time) {
	if e.Game != "" {
		r.game, r.stage, r.item = e.Game, "", ""
		r.itemStarted = time.Time{}
		r.selection = nil
	}
	if e.Stage != "" {
		key := workKey{r.game, e.Stage}
		before := r.plan[key]
		if e.Stage == r.stage && !r.itemStarted.IsZero() && e.Done > before.done {
			s := r.times[e.Stage]
			s.units += e.Done - before.done
			s.duration += now.Sub(r.itemStarted)
			r.times[e.Stage] = s
		}
		r.plan[key] = count{e.Done, e.Total}
		if r.stage != e.Stage || e.Item != "" && e.Item != r.item {
			r.action = ""
			r.part, r.partCount = "", count{}
		}
		if r.stage != e.Stage || e.Item != r.item {
			r.selection = nil
		}
		r.stage, r.item, r.itemStarted = e.Stage, e.Item, time.Time{}
		if e.Item != "" {
			r.itemStarted = now
		}
	}
	r.note(e.Message)
	if r.stage != loraStage {
		return
	}
	if e.LoRA != nil {
		r.selection = e.LoRA
	}
	switch {
	case e.Stage == "" && e.Total > 0:
		r.samplePart("Отбор", count{e.Done, e.Total}, now)
	case strings.HasPrefix(e.Message, "Обучение LoRA"):
		r.part, r.partCount = "", count{}
	case strings.HasPrefix(e.Message, "Проход "):
		var epoch count
		if n, _ := fmt.Sscanf(e.Message, "Проход %d/%d", &epoch.done, &epoch.total); n == 2 && epoch.done > 0 && epoch.done <= epoch.total {
			r.samplePart("Проходы", epoch, now)
		}
	}
}

func (r *runProgress) samplePart(label string, c count, now time.Time) {
	if r.part != label || c.done < r.partCount.done {
		r.firstCount, r.firstSample = c.done, now
	}
	if r.part != label || c != r.partCount {
		r.lastSample = now
	}
	r.part, r.partCount = label, c
}

func (r *runProgress) totals(stage string) count {
	var c count
	for k, n := range r.plan {
		if k.stage == stage {
			c.done += n.done
			c.total += n.total
		}
	}
	return c
}

// Для ещё не измеренных этапов используем среднее время единицы работы этой операции.
func (r *runProgress) remaining(now time.Time) (time.Duration, bool) {
	var pooled timingSample
	for _, s := range r.times {
		pooled.units += s.units
		pooled.duration += s.duration
	}
	if pooled.units == 0 {
		return 0, false
	}
	var remaining time.Duration
	for _, stage := range workStages {
		n := r.totals(stage)
		left := n.total - n.done
		if left <= 0 {
			continue
		}
		s := r.times[stage]
		if s.units == 0 {
			s = pooled
		}
		average := s.duration / time.Duration(s.units)
		remaining += average * time.Duration(left)
		if stage == r.stage && !r.itemStarted.IsZero() {
			remaining -= min(average, now.Sub(r.itemStarted))
		}
	}
	return remaining, true
}

type liveJob struct {
	operation string
	*runProgress
	cancel         context.CancelFunc
	once           sync.Once
	workErr        error
	stopping, quit bool
	stopAfter      chan struct{}
	quitAt         time.Time
	urgent, saving bool
	err            error
}

type liveTick struct{ job *liveJob }

type terminalKey struct{}
type terminalRequest struct {
	cmd    *exec.Cmd
	result chan error
}

func (j *liveJob) tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return liveTick{j} })
}

func (m *dashboard) startLive(label, stage string, games []gameEntry, work func(context.Context) error) tea.Cmd {
	ctx, cancel := context.WithCancel(m.selection())
	stop := make(chan struct{})
	ctx = activity.WithGracefulStop(ctx, stop)
	progress := m.resume
	if progress == nil {
		progress = newRunProgress(label, stage, games)
	}
	m.resume = nil
	j := &liveJob{operation: stage, runProgress: progress, cancel: cancel, stopAfter: stop}
	m.live, m.scroll, m.notice, m.failed = j, 0, "", false
	send := m.send
	ctx = activity.Observe(ctx, func(e activity.Event) { send(e) })
	if stage == "install" {
		ctx = context.WithValue(ctx, terminalKey{}, func(cmd *exec.Cmd) error {
			result := make(chan error, 1)
			send(terminalRequest{cmd, result})
			select {
			case err := <-result:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	return tea.Batch(j.tick(), func() tea.Msg {
		j.once.Do(func() {
			activity.Log(ctx, "Выбрана операция", "операция", label, "движок", engineFrom(ctx), "устройство", models.DeviceFrom(ctx))
			j.workErr = work(ctx)
			activity.Log(ctx, "Операция в меню завершена", "операция", label, "ошибка", j.workErr)
		})
		return jobResult{label, j.workErr}
	})
}

func (m *dashboard) liveKey(key string) tea.Cmd {
	j := m.live
	if j.ended.IsZero() {
		switch key {
		case "esc", "ctrl+c", "q", "й":
			activity.Log(m.ctx, "Запрошена остановка из меню", "клавиша", key, "операция", j.label)
			if (key == "q" || key == "й") && !j.stopping {
				j.stopping, j.quit, j.quitAt = true, true, time.Now()
				close(j.stopAfter)
				return nil
			}
			j.stopping = true
			j.quit = j.quit || key != "esc"
			j.urgent = true
			if j.quitAt.IsZero() {
				j.quitAt = time.Now()
			}
			j.cancel()
		}
		return nil
	}
	switch key {
	case "q", "й", "ctrl+c":
		return tea.Quit
	case "esc", "enter", "left":
		m.live = nil
		if j.err != nil && !j.stopping {
			if j.operation == previewStage && m.review != nil {
				m.page, m.scroll, m.notice, m.failed = reviewEditPage, 0, j.err.Error(), true
				return nil
			}
			m.problem(j.err)
		}
	}
	return nil
}

func clockText(d time.Duration) string {
	s := int(max(0, d.Seconds()))
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

func liveMeter(label string, n count, width int, active bool) string {
	if label == adaptStage {
		label = "Текст дубляжа"
	}
	mark := "  "
	if active {
		mark = paint(accent, "› ")
	}
	pct := 0
	if n.total > 0 {
		pct = min(100, max(0, n.done*100/n.total))
	}
	value := fmt.Sprintf("%d/%d  %3d%%", n.done, n.total, pct)
	labelWidth := max(1, min(13, width-ansi.StringWidth(value)-8))
	label = ansi.Truncate(label, labelWidth, "…")
	cells := max(1, min(36, width-labelWidth-4-ansi.StringWidth(value)))
	filled := cells * pct / 100
	return mark + label + strings.Repeat(" ", labelWidth-ansi.StringWidth(label)+1) + paint(accent, strings.Repeat("━", filled)) + paint(muted, strings.Repeat("─", cells-filled)) + " " + value
}

func (j *liveJob) lines(width, height int, now time.Time) []string {
	end := now
	if !j.ended.IsZero() {
		end = j.ended
	}
	elapsed := "Прошло " + clockText(end.Sub(j.started))
	eta := "Осталось · идёт замер"
	if d, ok := j.remaining(now); ok {
		if d > 0 {
			eta = "Осталось ≈ " + clockText(time.Duration(math.Ceil(d.Seconds()))*time.Second)
		} else {
			eta = "Осталось · уточняется"
		}
	}
	title := j.label
	if name := j.names[j.game]; len(j.names) > 1 && name != "" {
		title += " · " + name
	}
	switch {
	case !j.ended.IsZero():
		eta = "Готово"
		if j.stopping {
			eta = "Остановлено"
		} else if j.err != nil {
			eta = "Ошибка"
		}
	case j.stopping:
		eta = "Остановка…"
	}
	if width < 38 && j.ended.IsZero() && !j.stopping && eta == "Осталось · идёт замер" {
		eta = "Осталось …"
	}
	rows := []string{paint(accent, clean(title)), elapsed + "   " + eta}
	current := j.stage
	if current == "" {
		current = "Подготовка"
	}
	heading := "Сейчас"
	if !j.ended.IsZero() {
		heading = "Результат"
	}
	var meters []string
	columnWidth := width
	wide := width >= 76 && height >= 8
	if wide {
		columnWidth = min(45, width/2)
	}
	for _, stage := range workStages {
		c := j.totals(stage)
		if c.total > 0 {
			meters = append(meters, liveMeter(stage, c, columnWidth, stage == j.stage && j.ended.IsZero()))
		}
	}
	if len(meters) == 0 && j.stage != "" {
		if c := j.totals(j.stage); c.total > 0 {
			meters = append(meters, liveMeter(j.stage, c, columnWidth, j.ended.IsZero()))
		}
	}
	details := []string{paint(accent, heading) + " · " + current}
	detailWidth := width
	if wide {
		detailWidth = width - columnWidth - 4
	}
	addDetail := func(text string, limit int) {
		lines := strings.Split(ansi.Wrap(clean(text), detailWidth, "/"), "\n")
		details = append(details, lines[:min(len(lines), limit)]...)
	}
	if j.item != "" {
		addDetail(j.item, 2)
	}
	if j.selection != nil {
		counters := j.selection.String()
		if ansi.StringWidth(counters) <= detailWidth {
			details = append(details, counters)
		} else {
			for _, label := range j.selection.Labels() {
				addDetail(label, 2)
			}
		}
	}
	if j.err != nil && !j.stopping {
		if s := recoverableShortfall(j.err); s != nil {
			addDetail(fmt.Sprintf("Не хватает %d МиБ · %s. Резерв %s.", s.missingMiB(), s.phase, readableSize(s.reserve)), 3)
		} else {
			addDetail(j.err.Error(), 2)
		}
	} else if j.action != "" {
		addDetail(j.action, 3)
	}
	if wide {
		rows = append(rows, "")
		left := append([]string{paint(accent, "Ход этапов")}, meters...)
		for i := 0; i < max(len(left), len(details)); i++ {
			var a, b string
			if i < len(left) {
				a = ansi.Truncate(left[i], columnWidth, "…")
			}
			if i < len(details) {
				b = details[i]
			}
			rows = append(rows, a+strings.Repeat(" ", columnWidth-ansi.StringWidth(a))+paint(muted, "  │ ")+b)
		}
	} else {
		// В низком окне оставляем текущий счётчик рядом с действием.
		if len(rows)+len(details)+len(meters) > height {
			if j.stage != "" {
				c := j.totals(j.stage)
				rows = append(rows, liveMeter(j.stage, c, width, j.ended.IsZero()))
				details = details[1:]
			}
		} else {
			rows = append(rows, meters...)
		}
		rows = append(rows, details...)
	}
	history := j.history
	if len(history) > 0 && history[len(history)-1] == j.action {
		history = history[:len(history)-1]
	}
	space := height - len(rows) - 2
	if space > 0 && len(history) > 0 {
		rows = append(rows, "", paint(muted, "Последние действия"))
		var lines []string
		for _, message := range history[max(0, len(history)-space):] {
			for _, line := range wrapRows([]string{message}, width-2) {
				lines = append(lines, paint(muted, "  "+line))
			}
		}
		rows = append(rows, lines[max(0, len(lines)-space):]...)
	}
	return rows
}
