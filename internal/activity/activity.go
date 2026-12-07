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
	Retry                      bool
	Game, Stage, Item, Message string
	Done, Total                int
	LoRA                       *LoRASelection
}

// Candidates равен -1, пока акустический отбор ещё не дал результата.
type LoRASelection struct {
	Found, Candidates, Accepted, Limit int
}

func (s LoRASelection) Labels() []string {
	candidates := "—"
	if s.Candidates >= 0 {
		candidates = fmt.Sprint(s.Candidates)
	}
	return []string{fmt.Sprintf("Найдено %d", s.Found), "После предварительного отбора " + candidates, fmt.Sprintf("Принято %d/%d", s.Accepted, s.Limit)}
}

func (s LoRASelection) String() string { return strings.Join(s.Labels(), " · ") }

func (s LoRASelection) Report(ctx context.Context, checked int, action string) {
	Send(ctx, Event{LoRA: &s, Done: checked, Total: max(0, s.Candidates), Message: action})
	if !Enabled(ctx) {
		fmt.Printf("%s · %s\n", action, s)
	}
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
	case event.LoRA != nil:
		Log(ctx, event.Message, "отбор", event.LoRA.String())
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

// Retryf отмечает повтор работы в наблюдаемом задании и в терминале.
func Retryf(ctx context.Context, format string, args ...any) {
	if !Enabled(ctx) {
		Printf(ctx, format, args...)
		return
	}
	Send(ctx, Event{Message: strings.TrimSpace(fmt.Sprintf(format, args...)), Retry: true})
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

// Saved сообщает наблюдателю о завершении записи контрольной точки.
type savedKey struct{}

func ObserveSaved(ctx context.Context, fn func(string, string, error)) context.Context {
	return context.WithValue(ctx, savedKey{}, fn)
}
func Saved(ctx context.Context, stage, id string, err error) {
	if fn, ok := ctx.Value(savedKey{}).(func(string, string, error)); ok {
		fn(stage, id, err)
	}
}
