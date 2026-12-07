package dub

import (
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

const savingOnExit = "Сохранение прогресса перед выходом"

func (j *liveJob) exitView(width, height int, now time.Time) string {
	wait := max(time.Duration(0), now.Sub(j.quitAt))
	phase := "Завершается текущая операция"
	progress := count{}
	label := j.part
	estimate := "Осталось ≈ "
	var left time.Duration
	switch {
	case j.saving:
		phase = savingOnExit
	case j.urgent:
		phase = "Остановка текущего процесса"
	case j.stage == loraStage:
		phase = "Подготовка LoRA · " + j.item
		progress = j.partCount
		if j.part == "Отбор" {
			estimate = "До конца отбора ≈ "
		}
		if n := progress.done - j.firstCount; n > 0 {
			perUnit := j.lastSample.Sub(j.firstSample) / time.Duration(n)
			left = perUnit*time.Duration(progress.total-progress.done) - now.Sub(j.lastSample)
		}
	case j.stage == packStage:
		phase, progress = "Завершение архива", j.totals(packStage)
		label = "Архив"
	default:
		if j.item != "" {
			phase = j.stage + " · " + j.item
		}
		if sample := j.times[j.stage]; sample.units > 0 && !j.itemStarted.IsZero() {
			left = sample.duration/time.Duration(sample.units) - now.Sub(j.itemStarted)
		}
	}
	cells := max(1, min(32, width-6))
	bar := ""
	if progress.total > 0 {
		bar = liveMeter(label, progress, width, true)
	} else {
		i := int(wait.Seconds()) % cells
		bar = paint(muted, strings.Repeat("─", i)) + paint(accent, "━") + paint(muted, strings.Repeat("─", cells-1-i))
	}
	timing := "Ожидание " + clockText(wait)
	if left > 0 {
		timing += "   " + estimate + clockText(left.Round(time.Second))
	}
	rows := []string{paint(accent, "Завершение программы"), clean(phase), bar, timing}
	if !j.urgent && !j.saving {
		rows = append(rows, "Q ещё раз — прервать сейчас")
	}
	if j.selection != nil {
		rows = append(rows, strings.Split(ansi.Wrap(j.selection.String(), max(1, width), ""), "\n")...)
	}
	if j.action != "" && j.action != phase {
		rows = append(rows, clean(j.action))
	}
	rows = rows[:min(height, len(rows))]
	for i := range rows {
		rows[i] = ansi.Truncate(rows[i], width, "…")
	}
	return strings.Join(rows, "\n")
}
