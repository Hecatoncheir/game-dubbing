package dub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

const enoughRAM = "MemTotal: 33554432 kB\nMemAvailable: 8388608 kB\n"
const lowRAM = "MemTotal: 33554432 kB\nMemAvailable: 2621440 kB\n"

func TestRAMReserve(t *testing.T) {
	t.Setenv(ramReserveEnv, "")
	for total, want := range map[uint64]uint64{32768: 4096, 8192: 2048} {
		if got, err := ramReserve(total * mib); got != want*mib || err != nil {
			t.Fatal(got, err)
		}
	}
	for _, info := range []string{lowRAM, "", "MemTotal: 100 kB\nMemAvailable: 0 kB\n"} {
		if err := monitorRAM(context.Background(), func() string { return info }, func(context.Context) error {
			t.Fatal("обработка запущена без достаточного запаса ОЗУ")
			return nil
		}); !errors.Is(err, errRAM) {
			t.Fatal(err)
		}
	}
	t.Setenv(ramReserveEnv, "2048")
	if err := checkRAM(context.Background(), lowRAM, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ramReserveEnv, "-1")
	if err := checkRAM(context.Background(), enoughRAM, false); !errors.Is(err, errRAM) {
		t.Fatal(err)
	}
	t.Setenv(ramReserveEnv, "32768")
	if err := checkRAM(context.Background(), enoughRAM, false); err == nil || !strings.Contains(err.Error(), "уменьшите") {
		t.Fatal(err)
	}
}

func TestRAMStopsActiveWorkAndPreservesSaveError(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	var started atomic.Bool
	read := func() string {
		if started.Load() {
			return lowRAM
		}
		return enoughRAM
	}
	saveErr := errors.New("ошибка сохранения")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := monitorRAM(ctx, read, func(ctx context.Context) error {
		started.Store(true)
		<-ctx.Done()
		return errors.Join(ctx.Err(), saveErr)
	})
	if !errors.Is(err, errRAM) || !errors.Is(err, saveErr) || !strings.Contains(err.Error(), "2,5 ГиБ") {
		t.Fatal(err)
	}
}

func TestRAMRecoveryRestartsOnlyAfterCleanupAndStableMemory(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	var low atomic.Bool
	read := func() string {
		if low.Load() {
			return lowRAM
		}
		return enoughRAM
	}
	attempts, saved := 0, 0
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := resumeOnRAM(ctx, read, time.Millisecond, func(ctx context.Context) error {
		attempts++
		if attempts == 1 {
			saved = 1
			low.Store(true)
			<-ctx.Done()
			defer low.Store(false) // Выход из модели освободил её память.
			return ctx.Err()
		}
		if saved != 1 || attempts != 2 || ctx.Value(ramRecoveryKey{}) != true {
			t.Fatal("потерян результат или режим восстановления", saved, attempts)
		}
		saved++
		return nil
	})
	if err != nil || saved != 2 || attempts != 2 {
		t.Fatal(saved, attempts, err)
	}
}

func TestRAMRecoveryPreservesQuitAndIndependentErrors(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	diskErr := errors.New("ошибка записи WAV")
	if onlyRAMInterruption(errors.Join(errLowRAM, diskErr)) || onlyRAMInterruption(errChatHeadroom) ||
		!onlyRAMInterruption(errors.Join(errLowRAM, context.Canceled)) {
		t.Fatal("повтор мог скрыть независимую ошибку")
	}
	stop := make(chan struct{})
	ctx := activity.WithGracefulStop(context.Background(), stop)
	err := resumeOnRAM(ctx, func() string {
		select {
		case <-stop:
		default:
			close(stop)
		}
		return lowRAM
	}, time.Millisecond, func(context.Context) error {
		t.Fatal("запущена работа после Q")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestFishStartupRAMRespectsDesktopReserve(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	info := enoughRAM
	ctx := context.WithValue(context.Background(), chatRAMKey{}, &chatRAM{read: func() string { return info }})
	if err := checkFishStartupRAM(ctx); !errors.Is(err, errLowRAM) {
		t.Fatalf("ожидалась пауза до загрузки модели: %v", err)
	}
	info = "MemTotal: 33554432 kB\nMemAvailable: 16777216 kB\n"
	if err := checkFishStartupRAM(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFishRecoveryWaitsForColdStart(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	for _, tc := range []struct {
		device    models.Device
		targetGiB int
	}{{models.GPU, 12}, {models.CPU, 14}} {
		t.Run(tc.device.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			// Внешняя операция может работать в автоматическом режиме, а Fish — на CPU.
			ctx = models.WithDevice(ctx, models.CosyAuto)
			attempts := 0
			var reads atomic.Int32
			read := func() string {
				kib := tc.targetGiB * 1024 * 1024
				if reads.Add(1) < 8 {
					kib-- // Общий порог восстановления уже пройден.
				}
				return fmt.Sprintf("MemTotal: 33554432 kB\nMemAvailable: %d kB\n", kib)
			}
			err := resumeOnRAM(ctx, read, time.Millisecond, func(ctx context.Context) error {
				attempts++
				err := checkFishStartupRAM(models.WithDevice(ctx, tc.device))
				if err != nil {
					return fmt.Errorf("реплика: %w", err)
				}
				return nil
			})
			if err != nil || attempts != 2 {
				t.Fatalf("попыток %d, ошибка %v", attempts, err)
			}
		})
	}
}
