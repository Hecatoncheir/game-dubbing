package dub

import (
	"math"
	"time"
)

type scanUpdate struct {
	detail   string
	fraction float64
	at       time.Time
}

type scanProgress struct {
	started time.Time
	scanUpdate
}

func (s scanProgress) lines(width, height int, now time.Time) []string {
	elapsed := now.Sub(s.started)
	timing := "Осталось · идёт замер"
	// Первые быстрые проверки дают слишком мало данных. При задержке ждём следующего замера.
	measured := s.at.Sub(s.started)
	if s.fraction > 0 && measured >= 500*time.Millisecond {
		left := time.Duration(float64(measured)/s.fraction) - elapsed
		if left > 0 {
			timing = "Осталось ≈ " + clockText(time.Duration(math.Ceil(left.Seconds()))*time.Second)
		} else {
			timing = "Осталось · уточняется"
		}
	}
	// 100% означает, что результат проверки уже передан меню.
	bar := resourceBar("Проверка", min(99, math.Floor(100*s.fraction)), max(1, min(36, width-14)))
	if width >= 46 && !s.started.IsZero() {
		timing += "   Прошло " + clockText(elapsed)
	}
	lines := []string{bar, timing}
	if height >= 3 {
		lines = append(lines, clean(s.detail))
	}
	if height >= 4 {
		lines = append([]string{paint(accent, "Проверяю профили, программы и модели…")}, lines...)
	}
	return lines
}
