package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/dub"
	"github.com/spf13/pflag"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println("game-dubbing", version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	ctx, finish, logErr := activity.OpenJournal(ctx)
	if logErr != nil {
		fmt.Fprintln(os.Stderr, "Не удалось открыть журнал:", logErr)
	}
	err := dub.Run(ctx, os.Args[1:])
	if ctx.Err() != nil {
		activity.Log(ctx, "Получен сигнал остановки", "причина", context.Cause(ctx))
	}
	stop()
	if finish != nil {
		finish(err)
	}
	if activity.Canceled(err) {
		fmt.Fprintln(os.Stderr, "Работа остановлена. Для продолжения запустите ту же операцию.")
		os.Exit(130)
	}
	if err != nil && !errors.Is(err, pflag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "Ошибка:", err)
		if path := activity.JournalPath(ctx); path != "" {
			fmt.Fprintln(os.Stderr, "Журнал:", path)
		}
		os.Exit(1)
	}
}
