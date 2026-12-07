package models

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf8"

	"game-dubbing/internal/activity"
)

var errInferenceDeadline = errors.New("истекло время ожидания модели")

func speechTimeout(text string) time.Duration {
	return 3*time.Minute + min(17*time.Minute, time.Duration(utf8.RuneCountInString(text))*time.Second)
}

func InterruptedInference(err error) bool {
	if errors.Is(err, errInferenceDeadline) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled()
}

// RunInference повторяет оборванный вызов модели. Ограничение относится
// к одной реплике, поэтому длинная очередь не расходует время следующей реплики.
func RunInference(ctx context.Context, name string, limit time.Duration, run func(context.Context) error) error {
	for attempt := 1; ; attempt++ {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		call, cancel := context.WithTimeoutCause(ctx, limit, errInferenceDeadline)
		err := run(call)
		if cause := context.Cause(call); cause != nil {
			err = cause
		}
		cancel()
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		if !InterruptedInference(err) {
			return err
		}
		if attempt == 2 {
			return fmt.Errorf("%s: обе попытки прерваны: %w", name, err)
		}
		if err := activity.NextUnit(ctx); err != nil {
			return err
		}
		activity.Printf(ctx, "%s · повторяю расчёт той же реплики: %v\n", name, err)
	}
}
