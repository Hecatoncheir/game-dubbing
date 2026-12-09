package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"game-dubbing/internal/activity"
)

func TestSpeechProcessMemoryFollowsOnlyModelProcesses(t *testing.T) {
	dir := t.TempDir()
	add := func(pid, parent int, name, args string) {
		t.Helper()
		base := filepath.Join(dir, strconv.Itoa(pid))
		if err := os.Mkdir(base, 0700); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d %s %d", pid, name, parent, strings.Repeat("0 ", 19), (1<<20)/os.Getpagesize())
		if err := os.WriteFile(filepath.Join(base, "stat"), []byte(stat), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "cmdline"), []byte(args), 0600); err != nil {
			t.Fatal(err)
		}
	}
	add(10, 1, "ollama", "/usr/bin/ollama\x00serve\x00")
	add(11, 10, "ollama", "ollama\x00runner\x00")
	add(12, 11, "llama-server", "")
	add(13, 1, "llama-server", "")
	add(14, 1, "ollama", "ollama\x00ps\x00")
	add(18, 1, "python", "")
	add(20, 1, "python", "")
	add(21, 20, "worker ) thread", "")
	cosy, ollama, err := speechProcessMemory(dir, 20)
	if err != nil || cosy.totalMiB() != 2 || cosy.detail() != "20:python=1,21:worker ) thread=1" ||
		ollama.totalMiB() != 3 || ollama.detail() != "10:ollama=1,11:ollama=1,12:llama-server=1" {
		t.Fatal(cosy, ollama, err)
	}
}

func TestLineMemoryJournalsBoundariesAndReserve(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(ramReserveEnv, "4096")
	ctx, closeLog, err := activity.OpenJournal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog(nil)
	path := activity.JournalPath(ctx)
	err = monitorRAM(ctx, func() string { return enoughRAM }, func(ctx context.Context) error {
		end := beginLineMemory(ctx, "one")
		if err := checkRAM(ctx, enoughRAM, true); err != nil {
			t.Fatal(err)
		}
		end()
		if err := checkRAM(ctx, enoughRAM, true); err != nil {
			t.Fatal(err)
		}
		defer beginLineMemory(ctx, "two")()
		return checkRAM(ctx, lowRAM, false)
	})
	if !errors.Is(err, errRAM) {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, row := range strings.Split(string(raw), "\n") {
		if strings.Contains(row, "ОЗУ при озвучке") {
			rows = append(rows, row)
		}
	}
	want := []string{"one фаза=начало", "one фаза=замер", "one фаза=конец", "two фаза=начало", `two фаза="резерв ОЗУ"`, "two фаза=конец"}
	if len(rows) != len(want) {
		t.Fatal(rows)
	}
	for i, w := range want {
		if !strings.Contains(rows[i], "реплика="+w) || !strings.Contains(rows[i], "fish-s2-pro_rss_mib=0") || !strings.Contains(rows[i], "ollama_rss_mib=") {
			t.Fatal(rows[i])
		}
	}
}
