package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

const ramReserveEnv = "GAME_DUBBING_RAM_RESERVE_MIB"

var errRAM = errors.New("защита оперативной памяти")
var errLowRAM = fmt.Errorf("%w: достигнут резерв рабочего стола", errRAM)

func ramReserve(total uint64) (uint64, error) {
	raw := os.Getenv(ramReserveEnv)
	if raw == "" {
		return min(4096*mib, total/4), nil
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("%w: %s ожидает положительное число МиБ", errRAM, ramReserveEnv)
	}
	if n*mib >= total {
		return 0, fmt.Errorf("%w: уменьшите %s. Запрошено %d МиБ при общем объёме %d МиБ", errRAM, ramReserveEnv, n, total/mib)
	}
	return n * mib, nil
}

func procKiB(text, key string) uint64 {
	for _, line := range strings.Split(text, "\n") {
		if value, ok := strings.CutPrefix(line, key+":"); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(value, "kB")), 10, 64)
			return n
		}
	}
	return 0
}

func ramReserveLabel(m capacity) string {
	reserve, err := ramReserve(m.total)
	if err != nil {
		return err.Error()
	}
	return "резерв ОЗУ: " + readableSize(reserve)
}

func processRSSMiB() uint64 {
	return procKiB(readValue("/proc/self/status"), "VmRSS") / 1024
}

func returnIdleRAM() {
	debug.FreeOSMemory()
	trimNativeMemory()
}

func measuredRAM(info string) (capacity, uint64, error) {
	m := ramUsage(info)
	if m.total == 0 {
		return m, 0, fmt.Errorf("%w: недоступен замер MemAvailable в /proc/meminfo", errRAM)
	}
	reserve, err := ramReserve(m.total)
	return m, reserve, err
}

type fishStartupRAMError struct {
	need, reserve, available uint64
}

func (e *fishStartupRAMError) Error() string {
	return fmt.Sprintf("%v: загрузка Fish S2 Pro требует %s сверх резерва рабочего стола %s, доступно %s", errLowRAM, readableSize(e.need), readableSize(e.reserve), readableSize(e.available))
}

func (e *fishStartupRAMError) Unwrap() error { return errLowRAM }

func fishStartupHeadroom(ctx context.Context) uint64 {
	if models.DeviceFrom(ctx).Speech() == models.CPU {
		return 10 * 1024 * mib
	}
	return 8 * 1024 * mib
}

// Холодная загрузка кодека и весов Fish требует запаса до первого замера
// работающего синтезатора. Заполненный файловый кеш учтён в MemAvailable.
func checkFishStartupRAM(ctx context.Context) error {
	guard, ok := ctx.Value(chatRAMKey{}).(*chatRAM)
	if !ok {
		return nil
	}
	m, reserve, err := measuredRAM(guard.read())
	if err != nil {
		return err
	}
	need := fishStartupHeadroom(ctx)
	if m.total < reserve+need {
		return fmt.Errorf("%w: для холодной загрузки Fish S2 Pro с резервом рабочего стола требуется %s, установлено %s", errRAM, readableSize(reserve+need), readableSize(m.total))
	}
	if m.available < reserve+need {
		return &fishStartupRAMError{need: need, reserve: reserve, available: m.available}
	}
	return nil
}

func checkRAM(ctx context.Context, info string, record bool) error {
	m, reserve, err := measuredRAM(info)
	if err != nil {
		return err
	}
	low := m.available <= reserve
	if (record || low) && activity.JournalPath(ctx) != "" {
		heap := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
		metrics.Read(heap)
		activity.Log(ctx, "Замер памяти", "rss_mib", processRSSMiB(),
			"go_committed_mib", (heap[1].Value.Uint64()-heap[2].Value.Uint64())/mib,
			"heap_go_mib", heap[0].Value.Uint64()/mib, "ram_available_mib", m.available/mib,
			"ram_reserve_mib", reserve/mib, "swap_free_mib", procKiB(info, "SwapFree")/1024)
		if m, ok := ctx.Value(lineMemoryKey{}).(*lineMemory); ok {
			phase := "замер"
			if low {
				phase = "резерв ОЗУ"
			}
			m.sample(ctx, phase)
		}
	}
	if low {
		return fmt.Errorf("%w: доступно %s, резерв %s", errLowRAM, readableSize(m.available), readableSize(reserve))
	}
	return nil
}

// Контроль ОЗУ независим от опроса nvidia-smi и действует также при работе на CPU.
func withRAM(ctx context.Context, work func(context.Context) error) error {
	return withStageRAM(ctx, "render", work)
}

func withStageRAM(ctx context.Context, stage string, work func(context.Context) error) error {
	switch stage {
	case "render", "build", "lora", improveStage, "adapt":
		lease, err := models.EngineLease(engineFrom(ctx).id(), false)
		if err != nil {
			return err
		}
		defer lease.Close()
	}
	return resumeOnRAM(ctx, func() string { return readValue("/proc/meminfo") }, time.Second, work)
}

// Сохранение WAV и прогресса должно завершиться до повтора. Ошибку записи,
// даже объединённую с отменой по памяти, всегда возвращаем пользователю.
func onlyRAMInterruption(err error) bool {
	if err == errLowRAM || err == context.Canceled {
		return true
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, cause := range e.Unwrap() {
			if !onlyRAMInterruption(cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return onlyRAMInterruption(e.Unwrap())
	}
	return false
}

func resumeOnRAM(ctx context.Context, read func() string, poll time.Duration, work func(context.Context) error) error {
	pause := poll
	for {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		start := time.Now()
		err := monitorRAM(ctx, read, work)
		if errors.Is(err, errLowRAM) {
			returnIdleRAM()
		}
		if !errors.Is(err, errLowRAM) || !onlyRAMInterruption(err) || ctx.Err() != nil {
			return err
		}
		if time.Since(start) > 5*time.Minute {
			pause = poll
		}
		activity.Printf(ctx, "%v. Ожидаю восстановления ОЗУ для продолжения\n", err)
		var headroom uint64
		var fish *fishStartupRAMError
		if errors.As(err, &fish) {
			headroom = fish.need
		}
		if err := waitAfterRAM(ctx, read, poll, pause, headroom); err != nil {
			return err
		}
		activity.Retryf(ctx, "ОЗУ доступна. Продолжаю с сохранённого места\n")
		if ctx.Value(ramRecoveryKey{}) == nil {
			ctx = context.WithValue(ctx, ramRecoveryKey{}, true)
		}
		pause = min(30*poll, 2*pause)
	}
}

type ramRecoveryKey struct{}

func waitAfterRAM(ctx context.Context, read func() string, poll, pause time.Duration, headroom uint64) error {
	tick := time.NewTicker(poll)
	defer tick.Stop()
	var stable time.Time
	nextLog := time.Now().Add(30 * time.Second)
	for {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		m, reserve, err := measuredRAM(read())
		if err != nil {
			return err
		}
		target := reserve + max(headroom, min(2048*mib, (m.total-reserve)/4))
		switch {
		case m.available < target:
			stable = time.Time{}
		case stable.IsZero():
			stable = time.Now()
		case time.Since(stable) >= pause:
			return nil
		}
		if !time.Now().Before(nextLog) {
			activity.Printf(ctx, "Ожидаю восстановления ОЗУ · доступно %s, нужно %s\n", readableSize(m.available), readableSize(target))
			nextLog = time.Now().Add(30 * time.Second)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}
}

func monitorRAM(ctx context.Context, read func() string, work func(context.Context) error) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if err := checkRAM(ctx, read(), true); err != nil {
		activity.Log(ctx, "Остановка до начала обработки", "ошибка", err)
		return err
	}
	ctx, stop := context.WithCancelCause(ctx)
	ctx = context.WithValue(ctx, chatRAMKey{}, &chatRAM{read: read})
	if activity.JournalPath(ctx) != "" {
		m := &lineMemory{}
		ctx = models.TrackCosyPID(context.WithValue(ctx, lineMemoryKey{}, m), &m.cosyPID)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		nextLog := time.Now().Add(5 * time.Second)
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				record := !now.Before(nextLog)
				if err := checkRAM(ctx, read(), record); err != nil {
					activity.Log(ctx, "Останавливаю обработку", "устройство", models.DeviceFrom(ctx), "ошибка", err)
					stop(err)
					return
				}
				if record {
					nextLog = now.Add(5 * time.Second)
				}
			}
		}
	}()
	err := work(ctx)
	stop(nil)
	<-done
	if cause := context.Cause(ctx); errors.Is(cause, errRAM) {
		if err == nil || activity.Canceled(err) {
			return cause
		}
		if !errors.Is(err, cause) {
			return errors.Join(cause, err)
		}
	}
	return err
}
