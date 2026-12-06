package dub

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/activity"
)

func TestQwenTakeRetriesOnlyAtFrameLimit(t *testing.T) {
	const limit = 96
	const maxSamples = limit * 1920 // 80 мс при 24 кГц
	for _, tc := range []struct {
		name    string
		samples []int
		seeds   []int
		success bool
	}{
		{"короче на один отсчёт", []int{maxSamples - 1}, []int{43}, true},
		{"повтор", []int{maxSamples, 15 * 1920}, []int{43, 44}, true},
		{"третий вариант", []int{maxSamples, maxSamples, 13 * 1920}, []int{43, 44, 45}, true},
		{"все исчерпали лимит", []int{maxSamples, maxSamples, maxSamples}, []int{43, 44, 45}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var seeds []int
			var paths []string
			path, err := qwenTake(context.Background(), dir, limit, func(path string, seed int) error {
				i := len(seeds)
				if i >= len(tc.samples) || slices.Contains(paths, path) {
					t.Fatal("лишняя попытка или повторное использование файла", seeds, path)
				}
				seeds = append(seeds, seed)
				paths = append(paths, path)
				return writePCM(path, pcm16{rate: 24000, channels: 1, samples: make([]byte, tc.samples[i]*2)})
			})
			if !slices.Equal(seeds, tc.seeds) || (err == nil) != tc.success {
				t.Fatal(seeds, err)
			}
			if tc.success && path != paths[len(paths)-1] || !tc.success && (path != "" || !strings.Contains(err.Error(), "96 кадров")) {
				t.Fatal(path, err)
			}
		})
	}
}

func TestQwenTakePropagatesFailures(t *testing.T) {
	fail := errors.New("ошибка синтеза")
	for _, mode := range []string{"отмена", "ошибка процесса", "неверный WAV"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dir := t.TempDir()
			var calls int
			path, err := qwenTake(ctx, dir, 96, func(path string, seed int) error {
				calls++
				switch mode {
				case "отмена":
					cancel()
					return ctx.Err()
				case "ошибка процесса":
					return fail
				default:
					return os.WriteFile(path, []byte("не звук"), 0600)
				}
			})
			if calls != 1 || err == nil || path != "" || mode == "отмена" && !activity.Canceled(err) || mode == "ошибка процесса" && !errors.Is(err, fail) {
				t.Fatal(calls, path, err)
			}
		})
	}
}
