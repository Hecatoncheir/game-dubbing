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

func checkRAM(ctx context.Context, info string, record bool) error {
	m := ramUsage(info)
	if m.total == 0 {
		return fmt.Errorf("%w: недоступен замер MemAvailable в /proc/meminfo", errRAM)
	}
	reserve, err := ramReserve(m.total)
	if err != nil {
		return err
	}
	low := m.available <= reserve
	if (record || low) && activity.JournalPath(ctx) != "" {
		heap := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(heap)
		activity.Log(ctx, "Замер памяти", "rss_mib", processRSSMiB(),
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
		return fmt.Errorf("%w: доступно %s, резерв рабочего стола %s. Освободите ОЗУ и продолжите операцию", errRAM, readableSize(m.available), readableSize(reserve))
	}
	return nil
}

// Контроль ОЗУ независим от опроса nvidia-smi и действует также при работе на CPU.
func withRAM(ctx context.Context, work func(context.Context) error) error {
	return monitorRAM(ctx, func() string { return readValue("/proc/meminfo") }, work)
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
		debug.FreeOSMemory()
		trimNativeMemory()
		if err == nil || activity.Canceled(err) {
			return cause
		}
		if !errors.Is(err, cause) {
			return errors.Join(cause, err)
		}
	}
	return err
}
