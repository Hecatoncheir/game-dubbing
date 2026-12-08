package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

const mib = 1 << 20
const reserveEnv = "GAME_DUBBING_VRAM_RESERVE_MIB"

var errVRAM = fmt.Errorf("%w: защита видеопамяти", models.ErrDeviceUnavailable)

func desktopReserve() (uint64, error) {
	if raw := os.Getenv(reserveEnv); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || n == 0 {
			return 0, fmt.Errorf("%w: %s ожидает положительное число МиБ", errVRAM, reserveEnv)
		}
		return n * mib, nil
	}
	return 1024 * mib, nil
}

type vramShortfall struct {
	phase, card                string
	free, reserve, need, total uint64
}

func (s *vramShortfall) missingMiB() uint64 {
	return (s.reserve + s.need - s.free + mib - 1) / mib
}

func (s *vramShortfall) Error() string {
	return fmt.Sprintf("%s: %s · не хватает %d МиБ. %s · свободно %s, резерв рабочего стола %s. Освободите память или выберите CPU", errVRAM, s.phase, s.missingMiB(), s.card, readableSize(s.free), readableSize(s.reserve))
}

func (s *vramShortfall) Unwrap() error { return errVRAM }

// Ошибка записи прогресса или другая независимая причина должна дойти до пользователя.
func recoverableShortfall(err error) *vramShortfall {
	switch e := err.(type) {
	case *vramShortfall:
		if e.reserve+e.need <= e.total {
			return e
		}
	case interface{ Unwrap() []error }:
		var shortage *vramShortfall
		for _, cause := range e.Unwrap() {
			if activity.Canceled(cause) {
				continue
			}
			shortage = recoverableShortfall(cause)
			if shortage == nil {
				return nil
			}
		}
		return shortage
	case interface{ Unwrap() error }:
		return recoverableShortfall(e.Unwrap())
	}
	return nil
}

// Каждая попытка создаёт свои голосовые сессии и освобождает их перед ожиданием.
func resumeOnVRAM(ctx context.Context, progress func() int, work func(context.Context) error) error {
	lastRetry := -1
	for {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		err := withVRAM(ctx, work)
		shortage := recoverableShortfall(err)
		if shortage == nil || ctx.Err() != nil {
			return err
		}
		done := progress()
		if lastRetry == done {
			return err
		}
		lastRetry = done
		activity.Printf(ctx, "%s · не хватает %d МиБ. Ожидаю освобождения видеопамяти\n", shortage.phase, shortage.missingMiB())
		if waitErr := shortage.wait(ctx); waitErr != nil {
			return waitErr
		}
		activity.Retryf(ctx, "Видеопамяти достаточно. Продолжаю с сохранённого места\n")
	}
}

func (s *vramShortfall) wait(ctx context.Context) error {
	g := vramGuard{read: nvidiaReadings, quiet: true}
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	nextLog := time.Now().Add(30 * time.Second)
	for {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		_, err := g.budget(ctx, s.need, s.phase)
		if recoverableShortfall(err) == nil {
			return err
		}
		if !time.Now().Before(nextLog) {
			activity.Printf(ctx, "Ожидаю видеопамять для продолжения · %v\n", err)
			nextLog = time.Now().Add(30 * time.Second)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}
}

type vramKey struct{}

type vramGuard struct {
	// Эти поля использует только последовательный поток обработки реплик.
	quiet     bool
	evictCosy func()
	speech    *recorder
	chatUntil time.Time
	read      func(context.Context) ([]gpuReading, error)
	done      chan struct{}
	ctx       context.Context
	stop      context.CancelCauseFunc
}

func withVRAM(ctx context.Context, work func(context.Context) error) error {
	if models.DeviceFrom(ctx) != models.GPU {
		return work(ctx)
	}
	g := newVRAMGuard(ctx)
	err := work(g.ctx)
	g.close()
	if cause := context.Cause(g.ctx); errors.Is(cause, errVRAM) {
		if err == nil || activity.Canceled(err) {
			return cause
		}
		if !errors.Is(err, cause) {
			return errors.Join(cause, err)
		}
	}
	return err
}

func newVRAMGuard(parent context.Context) *vramGuard {
	ctx, stop := context.WithCancelCause(parent)
	g := &vramGuard{stop: stop, read: nvidiaReadings}
	g.ctx = context.WithValue(ctx, vramKey{}, g)
	return g
}

func (g *vramGuard) close() {
	g.stop(nil)
	if g.done != nil {
		<-g.done
	}
}

func (g *vramGuard) budget(ctx context.Context, need uint64, phase string) (uint64, error) {
	cards, err := g.read(ctx)
	if ctx.Err() != nil {
		return 0, context.Cause(ctx)
	}
	if err != nil || len(cards) == 0 {
		return 0, fmt.Errorf("%w: не удалось измерить свободную память NVIDIA. Проверьте nvidia-smi или выберите CPU", errVRAM)
	}
	var available uint64
	for i, card := range cards {
		m := card.memory
		if m.total == 0 {
			return 0, fmt.Errorf("%w: нет показаний видеопамяти %s", errVRAM, card.name)
		}
		reserve, err := desktopReserve()
		if err != nil {
			return 0, err
		}
		if need > 0 && !g.quiet {
			activity.Log(ctx, "Проверка видеопамяти", "этап", phase, "карта", card.name,
				"vram_free_mib", m.available/mib, "vram_reserve_mib", reserve/mib, "нужно_миб", need/mib)
		}
		if m.available < reserve+need {
			return 0, &vramShortfall{phase, card.name, m.available, reserve, need, m.total}
		}
		if g.ctx != nil && g.done == nil {
			activity.Printf(ctx, "%s · %s · резерв рабочего стола %s\n", card.name, capacityLabel(m), readableSize(reserve))
		}
		if i == 0 || m.available-reserve < available {
			available = m.available - reserve
		}
	}
	return available, nil
}

// Начинаем контроль только при первом обращении к моделям на GPU.
func gpuBudget(ctx context.Context, need uint64, phase string) (uint64, error) {
	g, _ := ctx.Value(vramKey{}).(*vramGuard)
	if models.DeviceFrom(ctx) != models.GPU {
		return 0, nil
	}
	if g == nil {
		return (&vramGuard{read: nvidiaReadings}).budget(ctx, need, phase)
	}
	budget, err := g.budget(ctx, need, phase)
	if err != nil && g.evictCosy != nil && ctx.Err() == nil {
		activity.Printf(ctx, "Освобождаю %s перед этапом «%s»\n", engineFrom(ctx), phase)
		g.evictCosy()
		g.evictCosy = nil
		budget, err = g.budget(ctx, need, phase)
	}
	if err != nil {
		return 0, err
	}
	if g.done == nil {
		activity.Printf(ctx, "GPU · доступно моделям после резерва рабочего стола: %s\n", readableSize(budget))
		g.done = make(chan struct{})
		go g.watch()
	}
	return budget, nil
}

func (g *vramGuard) watch() {
	defer close(g.done)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-tick.C:
			if _, err := g.budget(g.ctx, 0, "Контроль во время работы"); err != nil {
				if g.ctx.Err() == nil {
					activity.Log(g.ctx, "Остановка по защите видеопамяти", "причина", err)
				}
				g.stop(err)
				return
			}
		}
	}
}

// Даём Ollama время освободить собственный запрос по keep_alive, если обе
// модели помещаются лишь впритык. Чужие запросы к серверу не выгружаем.
func speechBudget(ctx context.Context, minimum, margin uint64, phase string) (uint64, error) {
	g, _ := ctx.Value(vramKey{}).(*vramGuard)
	budget, err := gpuBudget(ctx, minimum, phase)
	if g == nil || time.Until(g.chatUntil) <= 0 || budget >= minimum+margin {
		return budget, err
	}
	activity.Printf(ctx, "Ожидание освобождения видеопамяти GigaChat перед синтезом\n")
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	for budget < minimum+margin && time.Now().Before(g.chatUntil) {
		if err != nil && recoverableShortfall(err) == nil {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		case <-tick.C:
			budget, err = gpuBudget(ctx, minimum, phase)
		}
	}
	return budget, err
}
