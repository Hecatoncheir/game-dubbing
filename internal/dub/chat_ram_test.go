package dub

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

func TestChatRAMWaitsBeforeCPURequestAndResumes(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	prompts := fieldReplies(t, "translation", `{"translation":"Иду."}`)
	reads := 0
	g := &chatRAM{read: func() string {
		reads++
		if reads < 3 {
			// До очистки и сразу после неё для новой модели места мало.
			return enoughRAM
		}
		return "MemTotal: 33554432 kB\nMemAvailable: 12582912 kB\n"
	}}
	ctx, cancel := context.WithTimeout(models.WithDevice(context.Background(), models.CPU), 3*time.Second)
	defer cancel()
	got, err := translate(context.WithValue(ctx, chatRAMKey{}, g), "On my way.")
	if err != nil || got != "Иду." || len(*prompts) != 1 || reads != 3 || !g.cpuExpires.After(time.Now()) {
		t.Fatal(got, err, len(*prompts), reads, g.cpuExpires)
	}
}

func TestChatRAMOptionalKeepsFirstTakeWhileHardReserveStillStops(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	for _, tc := range []struct {
		name, info string
		hard       bool
	}{
		{"не хватает места для загрузки", enoughRAM, false},
		{"исчерпан резерв рабочего стола", lowRAM, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompts := fieldReplies(t, "line")
			ctx := models.WithDevice(context.Background(), models.CPU)
			ctx = context.WithValue(ctx, chatRAMKey{}, &chatRAM{read: func() string { return tc.info }})
			result, err := selectShortTake(ctx, "On my way.", "Направляюсь.", "Направл+яюсь.", false, &timingOverflow{2, 1}, nil)
			if len(*prompts) != 0 || result.revised != "" {
				t.Fatal(result, *prompts)
			}
			if tc.hard {
				if !errors.Is(err, errRAM) || errors.Is(err, errChatHeadroom) {
					t.Fatal(err)
				}
			} else if err != nil || !strings.Contains(result.review, "сохранена исходная формулировка") {
				t.Fatal(result, err)
			}
		})
	}
}

func TestChatRAMGracefulStopWhileWaiting(t *testing.T) {
	t.Setenv(ramReserveEnv, "4096")
	prompts := fieldReplies(t, "translation")
	stop := make(chan struct{})
	close(stop)
	ctx := activity.WithGracefulStop(models.WithDevice(context.Background(), models.CPU), stop)
	ctx = context.WithValue(ctx, chatRAMKey{}, &chatRAM{read: func() string { return enoughRAM }})
	_, err := translate(ctx, "On my way.")
	if !errors.Is(err, context.Canceled) || len(*prompts) != 0 {
		t.Fatal(err, *prompts)
	}
}

func TestChatRAMWarmCPU(t *testing.T) {
	warm := loadedModel{Size: 6000 * mib, Expires: time.Now().Add(chatKeepAlive)}
	if need := chatRAMNeed(models.CPU, warm); need != 512*mib {
		t.Fatal(need)
	}
	for _, entry := range []loadedModel{{}, {Size: warm.Size, Expires: time.Now()}, {Size: warm.Size, VRAM: warm.Size, Expires: warm.Expires}} {
		if need := chatRAMNeed(models.CPU, entry); need != coldChatCPU {
			t.Fatal(entry, need)
		}
	}
	// При смене устройства повторная загрузка успела бы вытеснить голосовую модель.
	ctx := context.WithValue(context.Background(), chatRAMKey{}, &chatRAM{cpuExpires: warm.Expires})
	for _, device := range []models.Device{models.Hybrid, models.GPU} {
		want := models.CPU
		if device == models.GPU {
			want = models.GPU
		}
		err := onChatDevice(models.WithDevice(ctx, device), func(ctx context.Context) error {
			if got := models.DeviceFrom(ctx); got != want {
				t.Fatalf("выбрано %s, нужно %s", got, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestOllamaRecoversAfterTemporaryDisconnect(t *testing.T) {
	calls := 0
	err := retryOllama(context.Background(), func() error {
		calls++
		if calls == 1 {
			return syscall.ECONNRESET
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
	invalid := errors.New("неверная конфигурация")
	calls = 0
	err = retryOllama(context.Background(), func() error { calls++; return invalid })
	if !errors.Is(err, invalid) || calls != 1 {
		t.Fatal(calls, err)
	}
	stop := make(chan struct{})
	ctx := activity.WithGracefulStop(context.Background(), stop)
	err = retryOllama(ctx, func() error { close(stop); return syscall.ECONNREFUSED })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
