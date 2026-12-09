package models

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestQwenSperoSharedStorage(t *testing.T) {
	for _, order := range [][]string{{"spero-1", "qwen3-tts"}, {"qwen3-tts", "spero-1"}} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("LOCALAPPDATA", filepath.Join(home, "cache"))
		t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
		q, _ := qwenDir()
		s, _ := speroPaths(context.Background())
		for _, p := range []string{filepath.Join(q, ggufAssets[0].name), filepath.Join(q, "source", "keep.py"), filepath.Join(s.root, "weights", "manifest.json")} {
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := RemoveEngineFiles(context.Background(), order[0]); err != nil {
			t.Fatal(err)
		}
		if !isFile(filepath.Join(q, "source", "keep.py")) {
			t.Fatal("потерян общий исходный код")
		}
		if ready, _ := HasEngineFiles(order[0]); ready {
			t.Fatal("удалённый движок всё ещё отображается", order)
		}
		if err := RemoveEngineFiles(context.Background(), order[1]); err != nil {
			t.Fatal(err)
		}
		if exists(filepath.Join(q, "source")) {
			t.Fatal("общие файлы остались после удаления обоих движков")
		}
	}
}

func TestEngineLease(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	read, err := EngineLease("spero-1", false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	other, err := EngineLease("qwen3-tts", false)
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	if f, err := EngineLease("qwen3-tts", true); err == nil {
		f.Close()
		t.Fatal("удаление во время синтеза")
	}
}
