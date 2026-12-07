package activity

import (
	"context"
	"errors"
	"os/exec"
)

type stopAfterUnitKey struct{}

func WithGracefulStop(ctx context.Context, stop <-chan struct{}) context.Context {
	return context.WithValue(ctx, stopAfterUnitKey{}, stop)
}

func StopRequested(ctx context.Context) <-chan struct{} {
	stop, _ := ctx.Value(stopAfterUnitKey{}).(<-chan struct{})
	return stop
}

type boundaryCheckKey struct{}

// Проверка межпроцессного запроса в самой точке сохранения дополняет канал для ожиданий.
func WithBoundaryCheck(ctx context.Context, check func() bool) context.Context {
	return context.WithValue(ctx, boundaryCheckKey{}, check)
}
func NextUnit(ctx context.Context) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if check, ok := ctx.Value(boundaryCheckKey{}).(func() bool); ok && check() {
		return context.Canceled
	}
	select {
	case <-StopRequested(ctx):
		return context.Canceled
	default:
		return nil
	}
}

// CommandContext может вернуть код завершения остановленного процесса.
func CommandError(ctx context.Context, err error) error {
	var exit *exec.ExitError
	if ctx.Err() != nil && errors.As(err, &exit) {
		return ctx.Err()
	}
	return err
}

// Если при остановке также произошла ошибка сохранения, её нужно показать.
func Canceled(err error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, cause := range e.Unwrap() {
			if !Canceled(cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return Canceled(e.Unwrap())
	default:
		return errors.Is(err, context.Canceled)
	}
}
