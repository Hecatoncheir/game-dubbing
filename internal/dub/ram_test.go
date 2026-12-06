package dub

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
