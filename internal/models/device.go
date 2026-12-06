package models

import (
	"context"
	"errors"
)

var ErrDeviceUnavailable = errors.New("выбранное устройство недоступно")

type Device uint8

const (
	GPU Device = iota
	CPU
)

func (d Device) String() string {
	if d == CPU {
		return "CPU"
	}
	return "GPU"
}

type deviceKey struct{}

func WithDevice(ctx context.Context, d Device) context.Context {
	return context.WithValue(ctx, deviceKey{}, d)
}

func DeviceFrom(ctx context.Context) Device {
	d, _ := ctx.Value(deviceKey{}).(Device)
	return d
}
