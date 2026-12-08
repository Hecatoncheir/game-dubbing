package dub

import (
	"context"
	"fmt"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

// В журнале холодная загрузка закреплённой GigaChat Q4_K_M на CPU занимала
// около 6450 МиБ. Оставляем место также для контекста и временных буферов.
const coldChatCPU = 7 * 1024 * mib

type chatRAMKey struct{}
type optionalChatKey struct{}
type chatVoicesKey struct{}

var errChatHeadroom = fmt.Errorf("%w: недостаточно ОЗУ для запроса GigaChat", errRAM)

// Доступ только из потока обработки реплик. Наблюдатель резерва лишь отменяет
// операцию и никогда не закрывает сессию, пока та исполняет нативный вызов.
type chatRAM struct {
	read       func() string
	cpuExpires time.Time
}

type chatVoices struct {
	profile *profile
	speech  *recorder
}

func withChatVoices(ctx context.Context, p *profile, r *recorder) context.Context {
	return context.WithValue(ctx, chatVoicesKey{}, chatVoices{p, r})
}

func chatRAMNeed(device models.Device, loaded loadedModel) uint64 {
	if device == models.GPU {
		// Видеопамять для весов уже проверена в admitChat.
		return 1024 * mib
	}
	if loaded.Size > 0 && loaded.VRAM == 0 && time.Until(loaded.Expires) > time.Second {
		return 512 * mib
	}
	return coldChatCPU
}

func prepareChatRAM(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	g, ok := ctx.Value(chatRAMKey{}).(*chatRAM)
	if !ok {
		return nil
	}
	m, reserve, err := measuredRAM(g.read())
	if err != nil {
		return err
	}
	device := models.DeviceFrom(ctx)
	var loaded loadedModel
	recovering, _ := ctx.Value(ramRecoveryKey{}).(bool)
	separate := recovering && device == models.CPU
	if !separate && m.available >= reserve+chatRAMNeed(device, loaded) {
		return nil
	}
	if device == models.CPU {
		loaded, err = loadedGigaChat(ctx)
		if err != nil {
			return err
		}
		if m.available >= reserve+chatRAMNeed(device, loaded) && (!separate || chatRAMNeed(device, loaded) < coldChatCPU) {
			return nil
		}
	}
	voices, _ := ctx.Value(chatVoicesKey{}).(chatVoices)
	fits := func() bool { return m.available >= reserve+chatRAMNeed(device, loaded) }
	reclaim := func(label string, release func()) error {
		before, rss := m.available, processRSSMiB()
		release()
		m, reserve, err = measuredRAM(g.read())
		activity.Log(ctx, "Освобождение ОЗУ перед GigaChat", "шаг", label, "устройство", device,
			"rss_до_миб", rss, "rss_после_миб", processRSSMiB(), "доступно_до_миб", before/mib, "доступно_после_миб", m.available/mib)
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	activity.Printf(ctx, "Освобождаю ОЗУ перед GigaChat · доступно %s, нужно сверх резерва %s\n", readableSize(m.available), readableSize(chatRAMNeed(device, loaded)))
	if err := reclaim("свободные страницы Go и нативных библиотек", returnIdleRAM); err != nil {
		return err
	}
	if (separate || !fits()) && voices.speech != nil && voices.speech.initialized {
		if err := reclaim("сессии ONNX речи", voices.speech.close); err != nil {
			return err
		}
	}
	if (separate || !fits()) && voices.profile != nil && voices.profile.cosy.Loaded() {
		if err := reclaim("процесс "+engineFrom(ctx).String(), voices.profile.releaseCosy); err != nil {
			return err
		}
	}
	if fits() {
		return nil
	}
	return g.waitForChat(ctx, m, reserve, device, loaded)
}

func (g *chatRAM) waitForChat(ctx context.Context, m capacity, reserve uint64, device models.Device, loaded loadedModel) error {
	optional, _ := ctx.Value(optionalChatKey{}).(bool)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var nextLog time.Time
	for {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		need := chatRAMNeed(device, loaded)
		switch {
		case m.available <= reserve:
			return fmt.Errorf("%w: доступно %s, резерв %s", errLowRAM, readableSize(m.available), readableSize(reserve))
		case m.available >= reserve+need:
			return nil
		case optional || reserve+need > m.total:
			return fmt.Errorf("%w: доступно %s, резерв %s, для модели нужно %s", errChatHeadroom,
				readableSize(m.available), readableSize(reserve), readableSize(need))
		}
		if !time.Now().Before(nextLog) {
			activity.Printf(ctx, "Ожидаю ОЗУ для GigaChat · доступно %s, с резервом нужно %s\n", readableSize(m.available), readableSize(reserve+need))
			nextLog = time.Now().Add(30 * time.Second)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
		var err error
		m, reserve, err = measuredRAM(g.read())
		if err != nil {
			return err
		}
	}
}

// При обратном переключении даём последнему CPU-запросу истечь по keep_alive,
// если GigaChat и загружаемый синтезатор вместе приблизятся к резерву.
func waitForSpeechRAM(ctx context.Context, need uint64) error {
	g, ok := ctx.Value(chatRAMKey{}).(*chatRAM)
	if !ok || time.Until(g.cpuExpires.Add(time.Second)) <= 0 {
		return nil
	}
	m, reserve, err := measuredRAM(g.read())
	recovering, _ := ctx.Value(ramRecoveryKey{}).(bool)
	if err != nil || (!recovering && m.available >= reserve+need) {
		return err
	}
	activity.Printf(ctx, "Ожидаю выгрузки GigaChat перед загрузкой голосовой модели\n")
	timer := time.NewTimer(time.Until(g.cpuExpires.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}
