package models

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAudioAnalysisCacheResumesAfterExit(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("нет Python для проверки кэша")
	}
	db := filepath.Join(t.TempDir(), "features.sqlite3")
	run := func(script string) ([]byte, error) {
		return exec.Command(python, "-c", audioAnalysisCacheScript+"\nimport os, sys\nc = AudioAnalysisCache(sys.argv[1])\n"+script, db).CombinedOutput()
	}
	out, err := run(`
c.get("A", "clip", lambda: [1, 2])
c.get("B", "clip", lambda: None)
def stop():
    os._exit(15)
c.get("C", "clip", stop)
`)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 15 {
		t.Fatalf("ожидалось прерывание при обработке третьего файла: %v %s", err, out)
	}
	out, err = run(`
def unexpected():
    raise AssertionError("уже проверенный WAV вычисляется повторно")
assert c.get("A", "clip", unexpected) == [1, 2]
assert c.get("B", "clip", unexpected) is None
assert c.get("C", "clip", lambda: 3) == 3
assert c.get("A", "cinema", lambda: 4) == 4
assert c.get("changed", "clip", lambda: 5) == 5
assert (c.hits, c.computed) == (2, 3)
`)
	if err != nil {
		t.Fatalf("возобновление отбора: %v %s", err, out)
	}
}
