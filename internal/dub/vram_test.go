package dub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

func gpuTestContext() context.Context {
	return models.WithDevice(context.Background(), models.GPU)
}

func TestDesktopReserve(t *testing.T) {
	t.Setenv(reserveEnv, "")
	if got, err := desktopReserve(); got != 1024*mib || err != nil {
		t.Fatal(got, err)
	}
	t.Setenv(reserveEnv, "3072")
	if got, err := desktopReserve(); got != 3072*mib || err != nil {
		t.Fatal(got, err)
	}
	t.Setenv(reserveEnv, "-200")
	if _, err := desktopReserve(); !errors.Is(err, errVRAM) {
		t.Fatal(err)
	}
}

func fakeNVIDIA(t *testing.T, free int) func(int) {
	t.Helper()
	root := t.TempDir()
	sample := filepath.Join(root, "sample")
	t.Setenv("VRAM_SAMPLE", sample)
	t.Setenv("PATH", root)
	t.Setenv(reserveEnv, "1536")
	script := "#!/bin/sh\nread -r line < \"$VRAM_SAMPLE\" || exit 1\necho \"$line\"\n"
	if err := os.WriteFile(filepath.Join(root, "nvidia-smi"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	set := func(n int) {
		line := fmt.Sprintf("NVIDIA, 0, 60, %d, %d, 12288\n", 12288-n, n)
		if err := atomicWrite(sample, []byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	set(free)
	return set
}

func TestReserveInterruptsActiveWork(t *testing.T) {
	set := fakeNVIDIA(t, 4096)
	ctx, cancel := context.WithTimeout(gpuTestContext(), 4*time.Second)
	defer cancel()
	err := withVRAM(ctx, func(ctx context.Context) error {
		budget, err := gpuBudget(ctx, 256*mib, "Проверка")
		if err != nil || budget != 2560*mib {
			t.Fatal(budget, err)
		}
		set(1500)
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, errVRAM) || !strings.Contains(err.Error(), "36 МиБ") {
		t.Fatal(err)
	}
}

func TestReserveBeforeChat(t *testing.T) {
	fakeNVIDIA(t, 2000)
	client := ollama
	defer func() { ollama = client }()
	calls := 0
	ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path != "/api/ps" {
			return nil, fmt.Errorf("запущена загрузка при нехватке памяти")
		}
		return loadedModelResponse(0), nil
	})}
	err := withVRAM(gpuTestContext(), func(ctx context.Context) error {
		_, err := requestChatField(ctx, "line", "проверка", "тест", 42)
		return err
	})
	if !errors.Is(err, errVRAM) || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestReserveRequiresValidMeasurementOnlyForGPU(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	work := func(ctx context.Context) error { _, err := gpuBudget(ctx, 128*mib, "Проверка"); return err }
	if err := withVRAM(gpuTestContext(), work); !errors.Is(err, errVRAM) {
		t.Fatal(err)
	}
	if err := withVRAM(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	if err := withVRAM(gpuTestContext(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestReserveOnEveryCard(t *testing.T) {
	t.Setenv(reserveEnv, "1536")
	g := vramGuard{read: func(context.Context) ([]gpuReading, error) {
		return []gpuReading{
			{name: "Первая", memory: capacity{available: 6000 * mib, total: 12288 * mib}},
			{name: "Вторая", memory: capacity{available: 2000 * mib, total: 8192 * mib}},
		}, nil
	}}
	if n, err := g.budget(context.Background(), 256*mib, "тест"); err != nil || n != 464*mib {
		t.Fatal(n, err)
	}
	if _, err := g.budget(context.Background(), 512*mib, "тест"); !errors.Is(err, errVRAM) || !strings.Contains(err.Error(), "Вторая") {
		t.Fatal(err)
	}
}

func TestSpeechFitsWithDefaultReserve(t *testing.T) {
	fakeNVIDIA(t, 1602)
	t.Setenv(reserveEnv, "")
	err := withVRAM(gpuTestContext(), func(ctx context.Context) error {
		budget, err := speechBudget(ctx, 128*mib, 0, "Синтез речи")
		if budget != 578*mib {
			t.Fatalf("доступно %d МиБ, ожидалось 578", budget/mib)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestResumeAfterVRAMShortfall(t *testing.T) {
	set := fakeNVIDIA(t, 1602)
	done, calls := 0, 0
	err := resumeOnVRAM(gpuTestContext(), func() int { return done }, func(ctx context.Context) error {
		calls++
		if calls > 1 {
			if _, err := gpuBudget(ctx, 128*mib, "Синтез речи"); err != nil {
				return err
			}
			done++
			if done == 2 {
				return nil
			}
		}
		set(1602)
		defer set(4096) // Память возвращается после закрытия моделей.
		_, err := gpuBudget(ctx, 128*mib, "Синтез речи")
		return fmt.Errorf("реплика %d: %w", done, err)
	})
	if err != nil || done != 2 || calls != 3 {
		t.Fatalf("готово %d, попыток %d: %v", done, calls, err)
	}
}

func TestResumeAfterVRAMInterrupt(t *testing.T) {
	set := fakeNVIDIA(t, 4096)
	ctx, cancel := context.WithTimeout(gpuTestContext(), 4*time.Second)
	defer cancel()
	calls := 0
	err := resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
		calls++
		if _, err := gpuBudget(ctx, 128*mib, "Синтез речи"); err != nil {
			return err
		}
		if calls == 1 {
			defer set(4096)
			set(1500)
			<-ctx.Done()
		}
		return ctx.Err()
	})
	if err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
}

func TestVRAMRecoveryLimits(t *testing.T) {
	set := fakeNVIDIA(t, 4096)
	calls := 0
	err := resumeOnVRAM(gpuTestContext(), func() int { return 0 }, func(ctx context.Context) error {
		calls++
		set(1602)
		defer set(4096)
		_, err := gpuBudget(ctx, 128*mib, "Синтез речи")
		return err
	})
	if !errors.Is(err, errVRAM) || calls != 2 {
		t.Fatal(calls, err)
	}
	saveErr := errors.New("ошибка записи")
	if recoverableShortfall(errors.Join(err, saveErr)) != nil {
		t.Fatal("ошибка сохранения должна остановить операцию")
	}
	if recoverableShortfall(&vramShortfall{reserve: 1536 * mib, need: 12000 * mib, total: 12288 * mib}) != nil {
		t.Fatal("запрос превышает полный объём карты")
	}
}

func TestCancelWhileWaitingForVRAM(t *testing.T) {
	fakeNVIDIA(t, 1602)
	ctx, cancel := context.WithCancel(gpuTestContext())
	defer cancel()
	ctx = activity.Observe(ctx, func(e activity.Event) {
		if strings.Contains(e.Message, "Ожидаю") {
			cancel()
		}
	})
	calls := 0
	err := resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
		calls++
		_, err := gpuBudget(ctx, 128*mib, "Синтез речи")
		return err
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestONNXCudaArenaExhaustion(t *testing.T) {
	cause := errors.New("BFCArena::AllocateRawInternal Available memory of 19258880 is smaller than requested bytes of 38389760")
	err := speechMemoryError(models.WithDevice(context.Background(), models.GPU), cause)
	var short *arenaShortfall
	if !errors.As(err, &short) || !errors.Is(err, errVRAM) || !errors.Is(err, cause) || short.requested-short.available != 19130880 {
		t.Fatal(err)
	}
	if err := speechMemoryError(models.WithDevice(context.Background(), models.CPU), cause); err != cause {
		t.Fatal(err)
	}
}
