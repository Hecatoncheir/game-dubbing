package dub

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestStartupProgressEstimate(t *testing.T) {
	start := time.Unix(100, 0)
	m := dashboard{loading: true, startup: scanProgress{started: start}}
	render := func(d time.Duration) string {
		return strings.Join(m.startup.lines(70, 10, start.Add(d)), "\n")
	}
	if got := render(0); !strings.Contains(got, "идёт замер") || strings.Contains(got, "≈") {
		t.Fatal(got)
	}
	m.Update(scanUpdate{"Проверка реплик", .25, start.Add(2 * time.Second)})
	if got := render(3 * time.Second); !strings.Contains(got, "Осталось ≈ 00:05") || !strings.Contains(got, "25%") || !strings.Contains(got, "Проверка реплик") {
		t.Fatal(got)
	}
	if got := render(10 * time.Second); !strings.Contains(got, "уточняется") {
		t.Fatal(got)
	}
	m.Update(scanUpdate{"Завершение проверки", 1, start.Add(11 * time.Second)})
	if got := render(11 * time.Second); strings.Contains(got, "100%") {
		t.Fatal(got)
	}
	m.afterScan(library{})
	if got := strings.Join(m.pageLines(), "\n"); strings.Contains(got, "Осталось") {
		t.Fatal(got)
	}
}

func TestStartupProgressInSmallTerminal(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	now := time.Now()
	m := dashboard{width: 28, height: 8, loading: true, resources: &resourceSample{}, scroll: 50,
		startup: scanProgress{started: now.Add(-time.Second), scanUpdate: scanUpdate{"Проверка", .1, now}}}
	view := m.View()
	if !strings.Contains(view, "10%") || !strings.Contains(view, "Осталось ≈") {
		t.Fatal(view)
	}
	lines := strings.Split(view, "\n")
	if len(lines) > m.height {
		t.Fatal(view)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > m.width {
			t.Fatal(line)
		}
	}
}
