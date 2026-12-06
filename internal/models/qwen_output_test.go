package models

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/activity"
)

const soxBanner = `SoX could not be found!

    If you do not have SoX, proceed here:
     - - - http://sox.sourceforge.net/ - - -

    If you do (or think that you should) have SoX, double-check your
    path variables.
`

func TestQwenTrainerReportsFailuresAndKeepsSoxWarningInJournal(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx, closeLog, err := activity.OpenJournal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog(nil)
	var messages []string
	ctx = activity.Observe(ctx, func(e activity.Event) { messages = append(messages, e.Message) })
	const probe = "/bin/sh: line 1: sox: command not found"
	const progress = "Кодирование 25 образцов · cuda:0"
	const failure = "sox FAIL formats: can't open input file"
	script := "#!/bin/sh\ncat >&2 <<'END'\n" + probe + "\n" + soxBanner + "END\n" +
		"echo '" + progress + "'\nprintf \"%s\" \"" + failure + "\" >&2\nexit 7\n"
	path := filepath.Join(t.TempDir(), "trainer")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	trainer := QwenTrainer{python: path}
	err = trainer.Train(ctx, "", "", 0)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("ожидалась ошибка процесса, получено %v", err)
	}
	if !slices.Equal(messages, []string{progress, failure}) {
		t.Fatalf("сообщения интерфейса: %q", messages)
	}
	log, err := os.ReadFile(activity.JournalPath(ctx))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(probe+"\n"+soxBanner+progress+"\n"+failure), "\n") {
		if !strings.Contains(string(log), strings.TrimSpace(line)) {
			t.Errorf("в журнале отсутствует %q", line)
		}
	}
}

func TestQwenTrainingOutputAcrossWrites(t *testing.T) {
	const probe = "/bin/sh: 1: sox: not found"
	const failure = "RuntimeError: SoX could not be found!"
	for _, tc := range []struct {
		name, input string
		want        []string
	}{
		{"полное сообщение", probe + "\n" + soxBanner + "Проход 1/5", []string{"Проход 1/5"}},
		{"без вывода оболочки", soxBanner + failure, []string{failure}},
		{"отдельная ошибка оболочки", probe, []string{probe}},
		{"неполное предупреждение", probe + "\nSoX could not be found!\n" + failure, []string{probe, "SoX could not be found!", failure}},
		{"окончание сообщения при выходе", "SoX could not be found!", []string{"SoX could not be found!"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var messages []string
			ctx := activity.Observe(context.Background(), func(e activity.Event) { messages = append(messages, e.Message) })
			display := qwenTrainingOutput{ctx: ctx}
			for i := range len(tc.input) {
				display.Write([]byte(tc.input[i : i+1]))
			}
			display.flush()
			if !slices.Equal(messages, tc.want) {
				t.Fatalf("получено %q, ожидалось %q", messages, tc.want)
			}
		})
	}
}
