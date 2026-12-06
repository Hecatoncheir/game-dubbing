// Package activity передаёт ход работы в интерфейс. Пакетные команды пишут в терминал.
package activity

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

type Event struct {
	Game, Stage, Item, Message string
	Done, Total                int
}

const Subtitles = "Субтитры"

type key struct{}

func Observe(ctx context.Context, send func(Event)) context.Context {
	return context.WithValue(ctx, key{}, send)
}

func Enabled(ctx context.Context) bool { return ctx.Value(key{}) != nil }

func Send(ctx context.Context, event Event) {
	switch {
	case event.Stage != "":
		Log(ctx, "Ход этапа", "этап", event.Stage, "реплика", event.Item, "готово", event.Done, "всего", event.Total)
	case event.Game != "":
		Log(ctx, event.Message, "профиль", event.Game)
	default:
		Log(ctx, event.Message)
	}
	if send, ok := ctx.Value(key{}).(func(Event)); ok {
		send(event)
	}
}

func Step(ctx context.Context, stage string, done, total int, item string) {
	Send(ctx, Event{Stage: stage, Done: done, Total: total, Item: item})
}

func Action(ctx context.Context, text string) { Send(ctx, Event{Message: text}) }

func Printf(ctx context.Context, format string, args ...any) {
	if Enabled(ctx) {
		Action(ctx, strings.TrimSpace(fmt.Sprintf(format, args...)))
		return
	}
	message := fmt.Sprintf(format, args...)
	Log(ctx, strings.TrimSpace(message))
	fmt.Print(message)
}

type diagnostics struct{ ctx context.Context }

func (d diagnostics) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		if line != "" {
			Action(d.ctx, line)
		}
	}
	return len(p), nil
}

func Stderr(ctx context.Context) io.Writer {
	if Enabled(ctx) {
		return diagnostics{ctx}
	}
	if JournalPath(ctx) != "" {
		return io.MultiWriter(os.Stderr, diagnostics{ctx})
	}
	return os.Stderr
}
