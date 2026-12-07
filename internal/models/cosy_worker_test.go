package models

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestResidentCosyReusesAndReapsWorker(t *testing.T) {
	dir := t.TempDir()
	c := &CosyRuntime{root: dir, env: dir}
	defer c.Close()
	py := filepath.Join(dir, "bin", "python")
	if err := os.Mkdir(filepath.Dir(py), 0700); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
echo '{"ready":true}'
while IFS= read -r line; do
	case "$line" in
		*oom*) echo '{"error":"CUDA out of memory","oom":true}'; exit 1 ;;
		*wait*) exec sleep 15 ;;
		*) echo '{"ready":true}' ;;
	esac
done
`
	if err := os.WriteFile(py, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var tracked atomic.Int64
	ctx := TrackCosyPID(WithDevice(context.Background(), CPU), &tracked)
	for i, adapter := range []string{"a", "b", "", "a"} {
		old := c.runner
		if err := c.request(ctx, 0, cosyRequest{Adapter: adapter}); err != nil {
			t.Fatal(err)
		}
		if i > 0 && c.runner != old {
			t.Fatal("движок перезапущен при смене адаптера")
		}
		if tracked.Load() != int64(c.runner.cmd.Process.Pid) {
			t.Fatal("замеры привязаны к неверному процессу")
		}
	}
	pid := c.runner.cmd.Process.Pid
	if err := c.request(ctx, 0, cosyRequest{Text: "oom"}); !errors.Is(err, ErrCosyVRAM) {
		t.Fatal(err)
	}
	if c.Loaded() || tracked.Load() != 0 || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		t.Fatal("процесс остался после ошибки")
	}
	if err := c.request(ctx, 0, cosyRequest{}); err != nil {
		t.Fatal(err)
	}
	cancelCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := c.request(cancelCtx, 0, cosyRequest{Text: "wait"}); !errors.Is(err, context.DeadlineExceeded) || c.Loaded() {
		t.Fatal(err)
	}
}

func TestCosyThreadOverride(t *testing.T) {
	t.Setenv("GAME_DUBBING_COSY_CPU_THREADS", "6")
	if n, err := cosyCPUThreads(); n != 6 || err != nil {
		t.Fatal(n, err)
	}
	t.Setenv("GAME_DUBBING_COSY_CPU_THREADS", "0")
	if _, err := cosyCPUThreads(); err == nil {
		t.Fatal("принято нулевое число потоков")
	}
}
