package dub

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"game-dubbing/internal/activity"
)

func shutdownProfile(t *testing.T) *profile {
	t.Helper()
	root := t.TempDir()
	for path, content := range map[string]string{
		"spec.yaml": exampleSpec, "original/s/one.wav": "образец", "translate_text/s/one.txt": "Раз",
	} {
		if err := atomicWrite(filepath.Join(root, path), []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := readProfile(root, "build")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInterruptedRecordingKeepsPreparedText(t *testing.T) {
	p := shutdownProfile(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	adapt := lineStep{adaptStage, func(l lineSpec) (lineState, error) {
		err := atomicWrite(p.file(p.Paths.DubText, l.ID+".txt"), []byte("Раз\n"))
		return p.inspectLine(l, p.Progress.Lines[l.ID]), err
	}}
	record := lineStep{audioStage, func(lineSpec) (lineState, error) {
		cancel()
		return lineState{}, ctx.Err()
	}}
	if err := p.processLines(ctx, adapt, record); !activity.Canceled(err) {
		t.Fatal(err)
	}
	p, err := readProfile(p.root, "build")
	if err != nil {
		t.Fatal(err)
	}
	state := p.Progress.Lines["s/one"]
	if state.State != "pending_dub" || state.Problem != "" || !state.Adapted || state.AdaptSource == "" {
		t.Fatal(state)
	}
	adapt.run = func(lineSpec) (lineState, error) {
		t.Fatal("текст готовился повторно")
		return lineState{}, nil
	}
	record.run = func(lineSpec) (lineState, error) { state.State = "ready"; return state, nil }
	if err := p.processLines(context.Background(), adapt, record); err != nil || p.Progress.Dubbed != 1 {
		t.Fatal(p.Progress, err)
	}
}

func TestGracefulExitSavesFinishedStepBeforeNext(t *testing.T) {
	p := shutdownProfile(t)
	stop := make(chan struct{})
	ctx := activity.WithGracefulStop(context.Background(), stop)
	adapt := lineStep{adaptStage, func(l lineSpec) (lineState, error) {
		close(stop)
		if ctx.Err() != nil {
			t.Fatal("текущая реплика отменена")
		}
		err := atomicWrite(p.file(p.Paths.DubText, l.ID+".txt"), []byte("Раз\n"))
		return p.inspectLine(l, p.Progress.Lines[l.ID]), err
	}}
	record := lineStep{audioStage, func(lineSpec) (lineState, error) {
		t.Fatal("после запроса выхода начался новый шаг")
		return lineState{}, nil
	}}
	if err := p.processLines(ctx, adapt, record); !activity.Canceled(err) {
		t.Fatal(err)
	}
	p, err := readProfile(p.root, "build")
	if err != nil {
		t.Fatal(err)
	}
	state := p.Progress.Lines["s/one"]
	if !state.Adapted || state.State != "pending_dub" {
		t.Fatal(state)
	}
}

func TestWhisperKilledDuringExit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	put := func(name, script string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	put("ffmpeg", "for out do :; done\ntouch \"$out\"")
	a := transcriber{binary: put("whisper", "touch \"$READY\"\nexec sleep 30")}
	ready := filepath.Join(dir, "ready")
	t.Setenv("READY", ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx, interrupt := context.WithCancel(ctx)
	defer interrupt()
	done := make(chan error, 1)
	go func() { _, err := a.recognize(ctx, "line.wav", "en"); done <- err }()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("Whisper завершился до отмены: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	interrupt()
	if err := <-done; !activity.Canceled(err) {
		t.Fatal("ожидалась штатная отмена", err)
	}
	a.binary = put("whisper", "kill -KILL $$")
	if _, err := a.recognize(context.Background(), "line.wav", "en"); err == nil || activity.Canceled(err) {
		t.Fatal("падение Whisper должно остаться ошибкой", err)
	}
}

func TestInterruptedArchiveKeepsPublishedFile(t *testing.T) {
	p := shutdownProfile(t)
	path := p.file(p.Paths.Dist, p.Package.Archive)
	for name, data := range map[string]string{path: "старый архив", p.file(p.Paths.Translate, "s/one.wav"): string(testPCM(1, 32))} {
		if err := atomicWrite(name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	p.Progress.Pending = 0
	p.Progress.Characters["hero"] = "ready"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = activity.Observe(ctx, func(e activity.Event) {
		if e.Message == "Завершение записи ZIP" {
			cancel()
		}
	})
	if err := p.processStages(ctx, "pack", ""); !activity.Canceled(err) || p.Progress.Archive != "pending" {
		t.Fatal(p.Progress.Archive, err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "старый архив" {
		t.Fatal(string(b), err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err := p.processStages(context.Background(), "pack", ""); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != 1 || z.File[0].Name != "Audio/one.wav" {
		t.Fatal(z.File)
	}
}

func TestFailedCheckpointCanBeRetried(t *testing.T) {
	p := shutdownProfile(t)
	path := filepath.Join(p.root, "spec.yaml")
	if err := os.Rename(path, path+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.save(); err == nil || activity.Canceled(errors.Join(context.Canceled, err)) {
		t.Fatal("ошибка сохранения должна быть видна при остановке", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	reopened, err := readProfile(p.root, "build")
	if err != nil || reopened.Progress.Translated != 1 {
		t.Fatal(reopened, err)
	}
}
