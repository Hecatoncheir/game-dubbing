package activity

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

type journalKey struct{}

type journal struct {
	path string
	log  *slog.Logger
}

// Каждая запись сразу передаётся файлу, в том числе перед вызовами нативных моделей.
func OpenJournal(ctx context.Context) (context.Context, func(error), error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return ctx, nil, err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	dir = filepath.Join(dir, "game-dubbing", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ctx, nil, err
	}
	path := filepath.Join(dir, time.Now().Format("2006-01-02")+".log")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return ctx, nil, err
	}
	j := journal{path, slog.New(slog.NewTextHandler(f, nil)).With("pid", os.Getpid())}
	ctx = context.WithValue(ctx, journalKey{}, j)
	j.log.Info("Запуск программы")
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		j.log.Warn("Не удалось включить аварийный вывод Go", "ошибка", err)
	}
	return ctx, func(err error) {
		switch {
		case err == nil:
			j.log.Info("Завершение программы")
		case Canceled(err):
			j.log.Info("Остановка программы", "причина", err)
		default:
			j.log.Error("Завершение программы", "ошибка", err)
		}
		debug.SetCrashOutput(nil, debug.CrashOptions{})
		if err := f.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "Ошибка закрытия журнала:", err)
		}
	}, nil
}

func JournalPath(ctx context.Context) string {
	j, _ := ctx.Value(journalKey{}).(journal)
	return j.path
}

func Log(ctx context.Context, message string, args ...any) {
	if j, ok := ctx.Value(journalKey{}).(journal); ok {
		j.log.Info(message, args...)
	}
}
