package dub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestResourceAccounting(t *testing.T) {
	before := parseCPU("cpu 10 0 10 60 20 0 0 0 0 0")
	after := parseCPU("cpu 35 0 10 80 25 0 0 0 25 0")
	if after.load(before) != 50 || before.load(cpuTicks{}) >= 0 || before.load(after) >= 0 {
		t.Fatal(before, after)
	}
	mem := ramUsage("MemTotal: 1024 kB\nMemFree: 64 kB\nMemAvailable: 256 kB\n")
	if mem.used != 768*1024 || mem.available != 256*1024 || mem.percent() != 75 {
		t.Fatal(mem)
	}
	if ramUsage("MemTotal: 1024 kB").percent() >= 0 || diskUsage(filepath.Join(t.TempDir(), "absent")).percent() >= 0 {
		t.Fatal("недоступные данные показаны как замер")
	}
}

func TestGPUReadings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nvidia-smi")
	t.Setenv("PATH", dir)
	for _, test := range []struct {
		row        string
		load, temp float64
		memory     capacity
	}{
		{"GeForce, 51, 65.34, 8192, 4096, 12288", 51, 65.34, capacity{8 << 30, 4 << 30, 12 << 30}},
		{"GeForce, [N/A], 32, [N/A], [N/A], [N/A]", -1, 32, capacity{}},
	} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho '"+test.row+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		g := readGPU(context.Background())
		if g.name != "GeForce" || g.load != test.load || g.temp != test.temp || g.memory != test.memory {
			t.Fatal(g)
		}
	}
}

func TestResourceViewDuringOperation(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	r := resourceSample{cpu: 37, temp: 71, gpu: gpuReading{"Карта", 55, 63, capacity{8 << 30, 4 << 30, 12 << 30}}, ram: capacity{8 << 30, 24 << 30, 32 << 30}, disk: capacity{100 << 30, 90 << 30, 200 << 30}, path: "Games/Dispatch"}
	j := &liveJob{runProgress: newRunProgress("Озвучка", "render", nil)}
	m := &dashboard{resources: &r, live: j, width: 90, height: 25}
	auto := m.View()
	for _, text := range []string{"CPU", "GPU", "ОЗУ", "Диск", "71 °C", "63 °C", "свободно 90,0 ГиБ", "Озвучка", "Прошло"} {
		if !strings.Contains(auto, text) {
			t.Fatalf("нет %q:\n%s", text, auto)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	details := m.View()
	for _, text := range []string{"Видеопамять", "Карта", "Games/Dispatch", "свободно 4,0 ГиБ", "всего 200,0 ГиБ"} {
		if !strings.Contains(details, text) {
			t.Fatalf("нет %q:\n%s", text, details)
		}
	}
	m.width, m.height = 32, 14
	for i := 0; i < 20; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	if !strings.Contains(m.View(), "Games/Dispatch") {
		t.Fatal(m.View())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.showResources || j.stopping || m.live != j {
		t.Fatal("просмотр показателей прервал работу")
	}
	for _, size := range [][2]int{{32, 14}, {40, 10}, {65, 20}, {90, 25}} {
		m.width, m.height = size[0], size[1]
		view := strings.Split(m.View(), "\n")
		if len(view) > m.height {
			t.Fatal(size, len(view))
		}
		for _, row := range view {
			if ansi.StringWidth(row) > m.width {
				t.Fatal(size, row)
			}
		}
	}
}
