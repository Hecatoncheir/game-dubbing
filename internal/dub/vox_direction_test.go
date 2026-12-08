package dub

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSavedVoxDirectionAcrossRuns(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("для первичного анализа нужен ffmpeg")
	}
	root := t.TempDir()
	const id = "episode-05/barks/abc"
	wav := filepath.Join(root, "original.wav")
	pcm := pcm16{channels: 1, rate: 8000, samples: make([]byte, 16000)}
	if err := writePCM(wav, pcm); err != nil {
		t.Fatal(err)
	}
	o := options{reference: wav, text: "Где ключи?", subtitle: "Где ключи?"}
	// Новый экземпляр профиля при каждом вызове имитирует перезапуск.
	direction := func(o options) (string, error) {
		p := profile{root: root}
		return p.savedVoxDirection(context.Background(), id, voxCPM.prompt(o.text, o.subtitle), o)
	}
	first, err := direction(o)
	if err != nil || !strings.Contains(first, "question") {
		t.Fatal(first, err)
	}
	files, err := filepath.Glob(filepath.Join(root, "translate_text_for_dub_instructions", id, "*.txt"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	saved, err := readTextFile(files[0])
	if err != nil || saved != first {
		t.Fatal(saved, err)
	}
	const edited = "Ask in a quiet whisper."
	if err := os.WriteFile(files[0], []byte(edited+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	whisper := o
	whisper.forceWhisper = true
	if got, err := direction(whisper); err != nil || !strings.Contains(got, "hushed whisper") {
		t.Fatal(got, err)
	}
	t.Setenv("PATH", t.TempDir()) // Повторный запуск анализа теперь завершился бы ошибкой.
	if got, err := direction(o); err != nil || got != edited {
		t.Fatal("правка должна пережить другую пробу и перезапуск", got, err)
	}
	otherText, otherSubtitle, otherMode := o, o, o
	otherText.text = "Вот ключи!"
	otherSubtitle.subtitle = "(вздох) Где ключи?"
	otherMode.noIntonation = true
	for _, changed := range []options{otherText, otherSubtitle, otherMode} {
		if got, err := direction(changed); err == nil {
			t.Fatalf("для изменённой пробы взята прежняя подсказка %q", got)
		}
	}
	pcm.samples[0] = 1
	if err := writePCM(wav, pcm); err != nil {
		t.Fatal(err)
	}
	if got, err := direction(o); err == nil {
		t.Fatalf("для другого звука взята прежняя подсказка %q", got)
	}
}

func TestVoxDirectionMovesEditedFiles(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	t.Setenv("LocalAppData", cache)
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	p := newProfile(t.TempDir())
	for _, tc := range []struct{ id, root, oldDir string }{
		{"episode-05/barks/abc", p.root, ".game-dubbing/voxcpm2/directions"},
		{"", filepath.Join(cache, "game-dubbing", "voxcpm2"), "directions"},
	} {
		key := signature("вариант реплики")
		name := filepath.Join(tc.id, key+".txt")
		old := filepath.Join(tc.root, tc.oldDir, name)
		want := filepath.Join(tc.root, "translate_text_for_dub_instructions", name)
		const edited = "Ask quietly.\n"
		if err := atomicWrite(old, []byte(edited)); err != nil {
			t.Fatal(err)
		}
		got, err := p.directionFile(tc.id, key)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
		if data, err := os.ReadFile(want); err != nil || string(data) != edited {
			t.Fatal(string(data), err)
		}
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Fatalf("прежний файл должен быть перенесён: %v", err)
		}
		if err := atomicWrite(old, []byte("Устаревший вариант")); err != nil {
			t.Fatal(err)
		}
		if _, err := p.directionFile(tc.id, key); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(want); err != nil || string(data) != edited {
			t.Fatal("перезаписана новая инструкция", err)
		}
	}
}

func TestFishDirectionUsesOriginalAndPreservesCues(t *testing.T) {
	o := options{english: "Come on, let's go!", text: "Пойдём!", subtitle: "(вздох) Пойдём!"}
	track := make([]voiceFrame, contourRate)
	if got := fishDirection(track, o); got != "[quick and conversational] [sigh]" {
		t.Fatal(got)
	}
	o.forceWhisper = true
	if got := fishPrompt(o.text, fishDirection(track, o)); got != "[whisper] [sigh] Пойдём!" {
		t.Fatal(got)
	}
}
