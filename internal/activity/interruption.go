package activity

import (
	"context"
	"errors"
	"os/exec"
)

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
