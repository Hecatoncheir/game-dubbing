package dub

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"game-dubbing/internal/activity"
)

type lineMemoryKey struct{}

type lineMemory struct {
	mu      sync.Mutex
	line    string
	cosyPID atomic.Int64
}

func beginLineMemory(ctx context.Context, id string) func() {
	m, ok := ctx.Value(lineMemoryKey{}).(*lineMemory)
	if !ok {
		return func() {}
	}
	m.mu.Lock()
	m.line = id
	m.write(ctx, "начало")
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.write(ctx, "конец")
		m.line = ""
	}
}

func (m *lineMemory) sample(ctx context.Context, phase string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.line != "" {
		m.write(ctx, phase)
	}
}

func (m *lineMemory) write(ctx context.Context, phase string) {
	pid := int(m.cosyPID.Load())
	label := "cosyvoice"
	if engineFrom(ctx) == spero {
		label = "spero-1"
	}
	if engineFrom(ctx) == fishS2 {
		label = "fish-s2-pro"
	}
	if engineFrom(ctx) == voxCPM {
		label = "voxcpm2"
	}
	fields := []any{"реплика", m.line, "фаза", phase, label + "_pid", pid}
	cosy, ollama, err := speechProcessMemory("/proc", pid)
	if err != nil {
		fields = append(fields, "ошибка_замера", err)
	} else {
		if pid != 0 && len(cosy) == 0 {
			fields = append(fields, label+"_rss_mib", "нет данных")
		} else {
			fields = append(fields, label+"_rss_mib", cosy.totalMiB())
		}
		fields = append(fields, label+"_процессы", cosy.detail(), "ollama_rss_mib", ollama.totalMiB(), "ollama_процессы", ollama.detail())
	}
	activity.Log(ctx, "ОЗУ при озвучке", fields...)
}

type memoryProcess struct {
	pid, parent int
	name        string
	rssKiB      uint64
}

type processGroup []memoryProcess

func (g processGroup) totalMiB() uint64 {
	var total uint64
	for _, p := range g {
		total += p.rssKiB
	}
	return total / 1024
}

func (g processGroup) detail() string {
	if len(g) == 0 {
		return "нет видимых"
	}
	parts := make([]string, 0, len(g))
	for _, p := range g {
		parts = append(parts, fmt.Sprintf("%d:%s=%d", p.pid, p.name, p.rssKiB/1024))
	}
	return strings.Join(parts, ",")
}

func readMemoryProcess(dir string, pid int) (memoryProcess, bool) {
	stat := readValue(filepath.Join(dir, "stat"))
	// Имя в /proc/PID/stat может содержать пробелы и закрывающие скобки.
	open, close := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || close <= open {
		return memoryProcess{}, false
	}
	f := strings.Fields(stat[close+1:])
	if len(f) < 22 {
		return memoryProcess{}, false
	}
	// Поля 4 и 24 — родительский PID и число резидентных страниц.
	parent, err := strconv.Atoi(f[1])
	pages, rssErr := strconv.ParseUint(f[21], 10, 64)
	return memoryProcess{pid, parent, stat[open+1 : close], pages * uint64(os.Getpagesize()/1024)}, err == nil && rssErr == nil
}

func speechProcessMemory(proc string, cosyPID int) (processGroup, processGroup, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, nil, err
	}
	children := make(map[int]processGroup)
	var cosy, ollama processGroup
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(proc, entry.Name())
		p, ok := readMemoryProcess(dir, pid)
		if !ok { // Процесс мог завершиться между чтением каталога и stat.
			continue
		}
		children[p.parent] = append(children[p.parent], p)
		if pid == cosyPID {
			cosy = append(cosy, p)
		}
		if p.name == "ollama" {
			args := strings.SplitN(readValue(filepath.Join(dir, "cmdline")), "\x00", 3)
			if len(args) >= 2 && args[1] == "serve" {
				ollama = append(ollama, p)
			}
		}
	}
	return processTree(cosy, children), processTree(ollama, children), nil
}

func processTree(roots processGroup, children map[int]processGroup) processGroup {
	var group processGroup
	seen := make(map[int]bool)
	for len(roots) > 0 {
		p := roots[0]
		roots = roots[1:]
		if seen[p.pid] {
			continue
		}
		seen[p.pid] = true
		group = append(group, p)
		roots = append(roots, children[p.pid]...)
	}
	slices.SortFunc(group, func(a, b memoryProcess) int { return a.pid - b.pid })
	return group
}
