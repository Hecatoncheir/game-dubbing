package dub

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type cpuTicks struct{ total, idle uint64 }

func parseCPU(line string) cpuTicks {
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTicks{}
	}
	var t cpuTicks
	// Гостевое время уже входит в user и nice. Ожидание ввода-вывода учитываем как простой.
	for i, field := range fields[1:min(9, len(fields))] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuTicks{}
		}
		t.total += n
		if i == 3 || i == 4 {
			t.idle += n
		}
	}
	return t
}

func (t cpuTicks) load(prev cpuTicks) float64 {
	if prev.total == 0 || t.total <= prev.total || t.idle < prev.idle {
		return -1
	}
	total, idle := t.total-prev.total, t.idle-prev.idle
	if idle > total {
		return -1
	}
	return 100 * float64(total-idle) / float64(total)
}

type capacity struct{ used, available, total uint64 }

func (c capacity) percent() float64 {
	if c.used+c.available == 0 {
		return -1
	}
	return 100 * float64(c.used) / float64(c.used+c.available)
}

func ramUsage(info string) capacity {
	var total, available uint64
	var ok bool
	for _, line := range strings.Split(info, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "kB" {
			continue
		}
		n, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = n * 1024
		case "MemAvailable:":
			available, ok = n*1024, true
		}
	}
	if !ok || total < available {
		return capacity{}
	}
	return capacity{total - available, available, total}
}

func diskUsage(path string) capacity {
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil || fs.Bfree > fs.Blocks {
		return capacity{}
	}
	block := uint64(fs.Bsize)
	return capacity{(fs.Blocks - fs.Bfree) * block, fs.Bavail * block, fs.Blocks * block}
}

func readValue(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

func number(s string) float64 {
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return -1
	}
	return n
}

func sensorTemperature(path string) float64 {
	n := number(readValue(path))
	if n < 0 || n > 160000 {
		return -1
	}
	return n / 1000
}

func cpuTemperature() float64 {
	hottest := -1.0
	files, _ := filepath.Glob("/sys/class/hwmon/hwmon*/name")
	for _, f := range files {
		switch readValue(f) {
		case "coretemp", "k10temp", "zenpower", "cpu_thermal":
			dir := filepath.Dir(f)
			inputs, _ := filepath.Glob(filepath.Join(dir, "temp*_input"))
			for _, input := range inputs {
				label := readValue(strings.TrimSuffix(input, "_input") + "_label")
				if label == "Tctl" || strings.HasPrefix(label, "Package id") || label == "" {
					hottest = max(hottest, sensorTemperature(input))
				}
			}
		}
	}
	return hottest
}

type gpuReading struct {
	name       string
	load, temp float64
	memory     capacity
}

func gpuMemory(used, available, total string) capacity {
	u, err := strconv.ParseUint(strings.TrimSpace(used), 10, 64)
	a, e := strconv.ParseUint(strings.TrimSpace(available), 10, 64)
	t, totalErr := strconv.ParseUint(strings.TrimSpace(total), 10, 64)
	if err != nil || e != nil || totalErr != nil || t == 0 || t > math.MaxUint64>>20 || u > t || a > t-u {
		return capacity{}
	}
	return capacity{u << 20, a << 20, t << 20}
}

func nvidiaReadings(ctx context.Context) ([]gpuReading, error) {
	limit, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(limit, "nvidia-smi", "--query-gpu=name,utilization.gpu,temperature.gpu,memory.used,memory.free,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil, err
	}
	var cards []gpuReading
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, ",")
		if len(f) != 6 {
			return nil, fmt.Errorf("неверный ответ nvidia-smi")
		}
		cards = append(cards, gpuReading{strings.TrimSpace(f[0]), number(f[1]), number(f[2]), gpuMemory(f[3], f[4], f[5])})
	}
	return cards, nil
}

func readGPU(ctx context.Context) gpuReading {
	if cards, err := nvidiaReadings(ctx); err == nil && len(cards) > 0 {
		return cards[0]
	}
	devices, _ := filepath.Glob("/sys/class/drm/card[0-9]*/device/gpu_busy_percent")
	for _, file := range devices {
		load := number(readValue(file))
		if load < 0 {
			continue
		}
		dir := filepath.Dir(file)
		g := gpuReading{name: filepath.Base(filepath.Dir(dir)), load: load, temp: -1}
		temps, _ := filepath.Glob(filepath.Join(dir, "hwmon/hwmon*/temp1_input"))
		if len(temps) > 0 {
			g.temp = sensorTemperature(temps[0])
		}
		used, err := strconv.ParseUint(readValue(filepath.Join(dir, "mem_info_vram_used")), 10, 64)
		total, e := strconv.ParseUint(readValue(filepath.Join(dir, "mem_info_vram_total")), 10, 64)
		if err == nil && e == nil && used <= total {
			g.memory = capacity{used, total - used, total}
		}
		return g
	}
	return gpuReading{load: -1, temp: -1}
}

type resourceSample struct {
	ticks     cpuTicks
	cpu, temp float64
	gpu       gpuReading
	ram, disk capacity
	path      string
}

func sampleResources(ctx context.Context, prev cpuTicks, path string) resourceSample {
	stat, _, _ := strings.Cut(readValue("/proc/stat"), "\n")
	ticks := parseCPU(stat)
	return resourceSample{ticks: ticks, cpu: ticks.load(prev), temp: cpuTemperature(),
		gpu: readGPU(ctx), ram: ramUsage(readValue("/proc/meminfo")), disk: diskUsage(path), path: path}
}

func readableSize(n uint64) string {
	size := float64(n)
	for _, unit := range []string{"Б", "КиБ", "МиБ", "ГиБ", "ТиБ"} {
		if size < 1024 || unit == "ТиБ" {
			return strings.ReplaceAll(fmt.Sprintf("%.1f %s", size, unit), ".", ",")
		}
		size /= 1024
	}
	return ""
}
