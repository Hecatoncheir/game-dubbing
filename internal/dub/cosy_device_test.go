package dub

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"game-dubbing/internal/models"
)

func TestCosyAutoFallsBackWhenGPUUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fail   error
		device models.Device
		want   []models.Device
	}{
		{"программный предел CUDA", models.ErrCosyVRAM, models.CosyAuto, []models.Device{models.GPU, models.CPU, models.CPU}},
		{"резерв рабочего стола", errVRAM, models.CosyAuto, []models.Device{models.GPU, models.CPU, models.CPU}},
		{"CUDA недоступна", models.ErrDeviceUnavailable, models.CosyAuto, []models.Device{models.GPU, models.CPU, models.CPU}},
		{"сбой процесса на GPU", io.ErrUnexpectedEOF, models.CosyAuto, []models.Device{models.GPU, models.CPU, models.CPU}},
		{"ошибка адаптера", errors.New("неверный файл адаптера"), models.CosyAuto, []models.Device{models.GPU}},
		{"штатная отмена", context.Canceled, models.CosyAuto, []models.Device{models.GPU}},
		{"строгий GPU", models.ErrCosyVRAM, models.GPU, []models.Device{models.GPU}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(reserveEnv, "1024")
			ctx := models.WithDevice(context.Background(), tc.device)
			p := &profile{}
			defer p.closeCosy()
			var got []models.Device
			run := func(ctx context.Context) error {
				d := models.DeviceFrom(ctx)
				got = append(got, d)
				if d == models.GPU {
					return tc.fail
				}
				return nil
			}
			err := p.onCosyDevice(ctx, run)
			if err == nil {
				err = p.onCosyDevice(ctx, run)
			}
			if !slices.Equal(got, tc.want) || (len(tc.want) == 1 && !errors.Is(err, tc.fail)) || (len(tc.want) > 1 && err != nil) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestCosyIdleGPUReserveFallsBackOnNextLine(t *testing.T) {
	setFree := fakeNVIDIA(t, 9000)
	ctx := models.WithDevice(context.Background(), models.CosyAuto)
	p := &profile{}
	defer p.closeCosy()
	if err := p.onCosyDevice(ctx, func(ctx context.Context) error { _, err := gpuBudget(ctx, 4096*mib, "CosyVoice"); return err }); err != nil {
		t.Fatal(err)
	}
	setFree(1000)
	select {
	case <-p.cosyGuard.ctx.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("при простое не сработал резерв GPU")
	}
	if err := p.onCosyDevice(ctx, func(ctx context.Context) error {
		if models.DeviceFrom(ctx) != models.CPU {
			t.Fatal("нет перехода на CPU")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p.cosyGuard != nil {
		t.Fatal("контроль завершённого процесса ещё активен")
	}
}
