package activity

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestJournalReceivesUIAndBatchEventsBeforeClose(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx, finish, err := OpenJournal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	Printf(ctx, "Сообщение пакетного запуска\n")
	var count int
	ui := Observe(ctx, func(Event) { count++ })
	Step(ui, "Озвучка", 1, 3, "герой · line-2")
	Stderr(ui).Write([]byte("сообщение ffmpeg\n"))
	path := JournalPath(ctx)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"time=", "pid=", "Сообщение пакетного запуска", "герой · line-2", "сообщение ffmpeg"} {
		if !strings.Contains(string(raw), s) {
			t.Fatalf("в журнале отсутствует %q", s)
		}
	}
	finish(errors.New("причина сбоя"))
	raw, err = os.ReadFile(path)
	if count != 2 || err != nil || !strings.Contains(string(raw), "причина сбоя") {
		t.Fatal(count, err, string(raw))
	}
}
