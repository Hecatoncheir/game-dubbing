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
)

func (d Device) String() string {
	switch d {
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

func WithDevice(ctx context.Context, d Device) context.Context {
	return context.WithValue(ctx, deviceKey{}, d)
}

func DeviceFrom(ctx context.Context) Device {
	d, _ := ctx.Value(deviceKey{}).(Device)
	return d
}
