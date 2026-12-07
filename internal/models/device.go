package models

import (
	"context"
	"errors"
)

var ErrDeviceUnavailable = errors.New("выбранное устройство недоступно")

type Device uint8

const (
	Hybrid Device = iota
	CPU
	GPU
	CosyAuto
)

func (d Device) String() string {
	switch d {
	case CosyAuto:
		return "CosyVoice GPU → CPU"
	case CPU:
		return "CPU"
	case GPU:
		return "GPU"
	default:
		return "Гибрид"
	}
}

// В гибридном режиме синтез и распознавание выполняются на процессоре.
func (d Device) Speech() Device {
	if d == GPU {
		return GPU
	}
	return CPU
}

type deviceKey struct{}
type deviceSetting struct {
	device   Device
	explicit bool
}

func WithDevice(ctx context.Context, d Device) context.Context {
	return context.WithValue(ctx, deviceKey{}, deviceSetting{device: d, explicit: true})
}

func WithDefaultDevice(ctx context.Context, d Device) context.Context {
	if DeviceIsExplicit(ctx) {
		return ctx
	}
	return context.WithValue(ctx, deviceKey{}, deviceSetting{device: d})
}

func DeviceIsExplicit(ctx context.Context) bool {
	s, _ := ctx.Value(deviceKey{}).(deviceSetting)
	return s.explicit
}

func DeviceFrom(ctx context.Context) Device {
	s, _ := ctx.Value(deviceKey{}).(deviceSetting)
	return s.device
}
