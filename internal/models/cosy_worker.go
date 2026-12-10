package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/platform"
)

var ErrCosyVRAM = errors.New("недостаточно видеопамяти для синтеза")

// Один процесс обслуживает последовательные запросы одной операции. Отдельный
// stdout для ответов позволяет передавать диагностику библиотеки прямо в CLI.
type cosyWorker struct {
	cmd        *exec.Cmd
	input      io.WriteCloser
	output     io.ReadCloser
	replies    *json.Decoder
	trackedPID *atomic.Int64
	qwenLog    *qwenTrainingOutput
}

type cosyPIDKey struct{}

// TrackCosyPID связывает замеры ОЗУ с процессом синтеза конкретной операции.
func TrackCosyPID(ctx context.Context, pid *atomic.Int64) context.Context {
	return context.WithValue(ctx, cosyPIDKey{}, pid)
}

type cosyRequest struct {
	Seed       int    `json:"seed,omitempty"`
	Voice      string `json:"voice,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	Reference  string `json:"reference"`
	Text       string `json:"text"`
	Output     string `json:"output"`
	Adapter    string `json:"adapter"`
}

func (c *CosyRuntime) Loaded() bool { return c != nil && c.runner != nil }

func (c *CosyRuntime) Close() {
	if !c.Loaded() {
		return
	}
	w := c.runner
	c.runner = nil
	// Освобождаем память сразу, в том числе если синтезатор не отвечает.
	_ = w.cmd.Cancel()
	_ = w.input.Close()
	_ = w.cmd.Wait()
	if w.qwenLog != nil {
		w.qwenLog.flush()
	}
	if w.trackedPID != nil {
		w.trackedPID.CompareAndSwap(int64(w.cmd.Process.Pid), 0)
	}
}

func cosyCPUThreads() (int, error) {
	value := os.Getenv("GAME_DUBBING_COSY_CPU_THREADS")
	if value == "" {
		available := runtime.GOMAXPROCS(0)
		if available >= 12 {
			return 6, nil
		}
		return min(3, available), nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 256 {
		return 0, fmt.Errorf("GAME_DUBBING_COSY_CPU_THREADS: укажите число от 1 до 256")
	}
	return n, nil
}

func (c *CosyRuntime) startWorker(ctx context.Context, budget uint64) error {
	device := DeviceFrom(ctx).Speech()
	threads := 3
	env := c.vars()
	if device == CPU {
		var err error
		threads, err = cosyCPUThreads()
		if err != nil {
			return err
		}
		env = append(env, "CUDA_VISIBLE_DEVICES=", "OMP_NUM_THREADS="+strconv.Itoa(threads), "MKL_NUM_THREADS="+strconv.Itoa(threads))
	}
	cmd := exec.CommandContext(ctx, filepath.Join(c.env, "bin/python"), "-u", "-c", c.script(false), "serve", filepath.Join(c.root, "weights"), device.String(), strconv.FormatUint(budget, 10))
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = activity.Stderr(ctx)
	var qwenLog *qwenTrainingOutput
	if c.speroSource != "" && activity.Enabled(ctx) {
		qwenLog = &qwenTrainingOutput{ctx: ctx}
		cmd.Stderr = qwenLog
	}
	platform.CommandGroup(cmd, true)
	cmd.WaitDelay = 2 * time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return err
	}
	activity.Printf(ctx, "Загрузка %s · %s · потоков CPU: %d\n", c.name(), device, threads)
	if err = cmd.Start(); err != nil {
		input.Close()
		output.Close()
		return err
	}
	tracked, _ := ctx.Value(cosyPIDKey{}).(*atomic.Int64)
	if tracked != nil {
		tracked.Store(int64(cmd.Process.Pid))
	}
	c.runner = &cosyWorker{cmd: cmd, input: input, output: output, replies: json.NewDecoder(output), trackedPID: tracked, qwenLog: qwenLog}
	return nil
}

func (w *cosyWorker) reply() error {
	var r struct {
		Ready, OOM, Unavailable, Inaudible bool
		Error                              string
	}
	if err := w.replies.Decode(&r); err != nil {
		return fmt.Errorf("ответ процесса синтеза: %w", err)
	}
	if r.OOM {
		return fmt.Errorf("%w: %s", ErrCosyVRAM, r.Error)
	}
	if r.Unavailable {
		return fmt.Errorf("%w: %s", ErrDeviceUnavailable, r.Error)
	}
	if r.Inaudible {
		return ErrInaudible
	}
	if !r.Ready {
		return fmt.Errorf("синтезатор: %s", r.Error)
	}
	return nil
}

func (c *CosyRuntime) request(ctx context.Context, budget uint64, req cosyRequest) error {
	return RunInference(ctx, c.name(), speechTimeout(req.Text), func(call context.Context) error {
		return c.exchange(ctx, call, budget, req)
	})
}

func (c *CosyRuntime) exchange(parent, call context.Context, budget uint64, req cosyRequest) (err error) {
	defer func() {
		if err != nil && !errors.Is(err, ErrInaudible) {
			c.Close()
		}
	}()
	fresh := !c.Loaded()
	if fresh {
		if err := c.startWorker(parent, budget); err != nil {
			return err
		}
	}
	w := c.runner
	// У последующих реплик может быть собственная отмена.
	stopped := make(chan struct{})
	stop := context.AfterFunc(call, func() {
		_ = w.cmd.Cancel()
		_ = w.output.Close()
		close(stopped)
	})
	defer func() {
		if !stop() {
			<-stopped
			err = context.Cause(call)
		}
	}()
	if fresh {
		if err := w.reply(); err != nil {
			return err
		}
	}
	if err := json.NewEncoder(w.input).Encode(req); err != nil {
		return err
	}
	return w.reply()
}
