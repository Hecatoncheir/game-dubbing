package dub

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type resourceTick struct{}

func (m *dashboard) measureResources() tea.Cmd {
	path := "."
	if g := m.current(); g != nil {
		path = g.root
	} else if len(m.games) > 0 {
		path = filepath.Dir(m.games[0].root)
	}
	if m.live != nil && m.live.game != "" {
		path = m.live.game
	}
	var prev cpuTicks
	if m.resources != nil {
		prev = m.resources.ticks
	}
	ctx := m.ctx
	return func() tea.Msg {
		m.resourceRead.Lock()
		defer m.resourceRead.Unlock()
		if ctx.Err() != nil {
			return nil
		}
		return sampleResources(ctx, prev, path)
	}
}

func nextResourceTick() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return resourceTick{} })
}

func resourceBar(label string, value float64, cells int) string {
	if value < 0 {
		return label + "  —"
	}
	percent := min(100, int(math.Round(value)))
	filled := (percent*cells + 50) / 100
	return fmt.Sprintf("%s %s%s %d%%", label, paint(accent, strings.Repeat("━", filled)),
		paint(muted, strings.Repeat("─", cells-filled)), percent)
}

func temperatureLabel(n float64) string {
	if n < 0 {
		return ""
	}
	return fmt.Sprintf("  %.0f °C", n)
}

func capacityLabel(c capacity) string {
	if c.total == 0 {
		return "нет данных"
	}
	return "занято " + readableSize(c.used) + " · свободно " + readableSize(c.available)
}

func reserveLabel(memory capacity) string {
	reserve, err := desktopReserve()
	if err != nil {
		return err.Error()
	}
	free := memory.available
	return "резерв " + readableSize(reserve) + " · доступно моделям " + readableSize(free-min(free, reserve))
}

func (m *dashboard) resourceFooter() []string {
	r := m.resources
	if r == nil || m.showResources || (m.loading && m.height < 12) {
		return nil
	}
	width := m.bodyWidth()
	if width < 60 || m.height < 20 {
		cells := max(1, min(6, (width-22)/2))
		cpu := resourceBar("CPU", r.cpu, cells) + "  " + resourceBar("GPU", r.gpu.load, cells)
		if m.height < 14 {
			return []string{cpu}
		}
		return []string{cpu, resourceBar("ОЗУ", r.ram.percent(), cells) + "  " + resourceBar("Диск", r.disk.percent(), cells)}
	}
	heading := "Ресурсы компьютера · M подробнее"
	if m.device != models.CPU && r.gpu.memory.total > 0 {
		heading += " · VRAM: " + reserveLabel(r.gpu.memory)
	}
	return []string{
		paint(muted, heading),
		resourceBar("CPU ", r.cpu, 10) + temperatureLabel(r.temp) + "     " + resourceBar("GPU", r.gpu.load, 10) + temperatureLabel(r.gpu.temp),
		resourceBar("ОЗУ ", r.ram.percent(), 10) + "  " + capacityLabel(r.ram),
		resourceBar("Диск", r.disk.percent(), 10) + "  " + capacityLabel(r.disk),
	}
}

func (m *dashboard) resourceDetails() []string {
	r := m.resources
	rows := []string{paint(accent, "Ресурсы компьютера")}
	if r == nil {
		return append(rows, "Считываю показания…")
	}
	cells := min(16, max(4, m.bodyWidth()-21))
	detail := func(s string) {
		rows = append(rows, strings.Split(ansi.Wrap(s, m.bodyWidth(), "/"), "\n")...)
	}
	rows = append(rows, "", resourceBar("CPU", r.cpu, cells)+temperatureLabel(r.temp))
	rows = append(rows, resourceBar("GPU", r.gpu.load, cells)+temperatureLabel(r.gpu.temp))
	if r.gpu.name != "" {
		detail(clean(r.gpu.name))
	}
	memory := func(label string, c capacity) {
		rows = append(rows, "", resourceBar(label, c.percent(), cells))
		if c.total > 0 {
			detail("всего " + readableSize(c.total) + " · " + capacityLabel(c))
		} else {
			detail("нет данных")
		}
	}
	memory("ОЗУ", r.ram)
	if r.ram.total > 0 {
		detail(ramReserveLabel(r.ram))
	}
	if r.gpu.memory.total > 0 {
		memory("Видеопамять", r.gpu.memory)
		if m.device != models.CPU {
			detail(reserveLabel(r.gpu.memory))
		}
	}
	memory("Диск", r.disk)
	detail(clean(r.path))
	if m.ctx != nil {
		if path := activity.JournalPath(m.ctx); path != "" {
			detail("Журнал: " + path)
		}
	}
	return rows
}
