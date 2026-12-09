package dub

import (
	"archive/zip"
	"context"
	"go.yaml.in/yaml/v3"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const readyTreeSpec = "version: 1\ngame: Пример\npackage: {archive: готово.zip, tree: ready}\n"

func TestPackTreeThroughGameCommand(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := atomicWrite(filepath.Join(root, path), []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	first, second := string(testPCM(1, 21)), string(testPCM(1, 32))
	write("spec.yaml", readyTreeSpec)
	write("ready/Игра/Audio/one.wav", first)
	write("ready/Игра/Scenes/test.bank", "банк")
	write("translate_text/one.txt", "субтитр")
	if err := os.MkdirAll(filepath.Join(root, "ready", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	run := func(stage string) {
		t.Helper()
		if err := runGame(context.Background(), []string{root, "--stage", stage}); err != nil {
			t.Fatal(err)
		}
	}
	run("build")
	archive := filepath.Join(root, "dist", "готово.zip")
	list := func() map[string]string {
		t.Helper()
		z, err := zip.OpenReader(archive)
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		files := map[string]string{}
		for _, f := range z.File {
			r, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(r)
			r.Close()
			if err != nil {
				t.Fatal(err)
			}
			files[f.Name] = string(b)
		}
		return files
	}
	expected := map[string]string{"empty/": "", "Игра/": "", "Игра/Audio/": "", "Игра/Audio/one.wav": first, "Игра/Scenes/": "", "Игра/Scenes/test.bank": "банк"}
	if got := list(); !reflect.DeepEqual(got, expected) {
		t.Fatal(got)
	}
	write("ready/Игра/Audio/one.wav", second)
	expected["Игра/Audio/one.wav"] = second
	if err := os.Remove(filepath.Join(root, "ready/Игра/Scenes/test.bank")); err != nil {
		t.Fatal(err)
	}
	delete(expected, "Игра/Scenes/test.bank")
	write("ready/two.ogg", "другая речь")
	expected["two.ogg"] = "другая речь"
	run("pack")
	if got := list(); !reflect.DeepEqual(got, expected) {
		t.Fatal(got)
	}
	if err := os.Symlink(filepath.Join(root, "spec.yaml"), filepath.Join(root, "ready", "link")); err != nil {
		t.Fatal(err)
	}
	if err := runGame(context.Background(), []string{root, "--stage", "pack"}); err == nil {
		t.Fatal("упакована ссылка")
	}
	if got := list(); !reflect.DeepEqual(got, expected) {
		t.Fatal("потерян прежний ZIP")
	}
}

func TestLegacyProfileProgressAndSpokenFiles(t *testing.T) {
	p, item, _ := reviewFixture(t)
	id := item.line.ID
	// Возвращаем прогресс к формату, который записывала версия 0.9.
	s := p.Progress.Lines[id]
	s.Reviewed = true
	p.Progress.Lines[id] = s
	node := p.document.Content[0]
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == "progress" {
			if err := node.Content[i+1].Encode(p.Progress); err != nil {
				t.Fatal(err)
			}
		}
	}
	data, err := yaml.Marshal(&p.document)
	if err != nil {
		t.Fatal(err)
	}
	if err = atomicWrite(filepath.Join(p.root, "spec.yaml"), data); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(p.file(progressFile, "")); err != nil {
		t.Fatal(err)
	}
	old := p.file(p.Paths.Translate, id+".txt")
	moved := p.file(".game-dubbing/legacy-spoken", id+".txt")
	unrelated := p.file(p.Paths.Translate, "заметка.txt")
	if err = atomicWrite(unrelated, []byte("моя заметка")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = runGame(context.Background(), []string{p.root, "--stage", "status"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(old); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = os.Stat(unrelated); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(moved); err != nil || string(text) != "Текущий.\n" {
		t.Fatal(string(text), err)
	}
	if err = os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	p, err = readProfile(p.root, "status")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := p.Progress.Lines[id]; got.State != "ready" || !got.Reviewed || got.MaxSpeed != s.MaxSpeed || got.Audio != s.Audio {
		t.Fatal(got)
	}
	raw, err := os.ReadFile(filepath.Join(p.root, "spec.yaml"))
	if err != nil || strings.Contains(string(raw), s.Audio) || !strings.Contains(string(raw), progressFile) {
		t.Fatal(string(raw), err)
	}
}
