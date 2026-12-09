package dub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareSteamFromPortableRecipe(t *testing.T) {
	_, installed := steamFixture(t)
	modules := t.TempDir()
	t.Setenv("GAME_DUBBING_PREPARE_DIR", modules)
	write := func(path string, data []byte) {
		t.Helper()
		if err := atomicWrite(path, data); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(modules, "Demo.json"), []byte(`{"version":1,"app_id":"42","profile":"Demo","format":"wav","requires":["sounds/voice.wav"],"lines":[{"id":"chapter/hello","character":"actor","audio":"sounds/voice.wav","source_text":"dialog/en.txt","russian_text":"dialog/ru.txt"}]}`))
	write(filepath.Join(modules, "Broken.json"), []byte("{"))
	ctx := context.Background()
	l, err := availablePreparations(ctx)
	if err != nil || len(l.Games) != 0 || len(l.Notes) == 0 {
		t.Fatal(l, err)
	}
	wav := testPCM(1, 1, 2, -3, 4)
	write(filepath.Join(installed, "sounds/voice.wav"), wav)
	write(filepath.Join(installed, "dialog/en.txt"), []byte("Hello"))
	write(filepath.Join(installed, "dialog/ru.txt"), []byte("Привет"))
	l, err = availablePreparations(ctx)
	if err != nil || len(l.Games) != 1 || len(l.Libraries) == 0 {
		t.Fatal(l, err)
	}
	games := t.TempDir()
	g := l.Games[0]
	if err = g.prepare(ctx, games); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(games, "Demo")
	p, err := readProfile(root, "build")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Lines) != 1 || p.Package.Files[0].Target != "sounds/voice.wav" || p.Characters["actor"].Reference != "chapter/hello.wav" {
		t.Fatal(p.spec)
	}
	for name, want := range map[string]string{"original/chapter/hello.wav": string(wav), "original_text/chapter/hello.txt": "Hello", "translate_text/chapter/hello.txt": "Привет"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(raw) != want {
			t.Fatal(name, err)
		}
	}
	if err = g.prepare(ctx, games); err == nil {
		t.Fatal("повторная подготовка должна сохранить существующий профиль")
	}
	write(filepath.Join(installed, "sounds/voice.wav"), []byte("повреждено"))
	other := t.TempDir()
	if err = g.prepare(ctx, other); err == nil {
		t.Fatal("ожидалась ошибка WAV")
	}
	entries, err := os.ReadDir(other)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
func TestPrepareOfferWithoutProfiles(t *testing.T) {
	m := dashboard{ctx: context.Background()}
	if m.open() == nil || m.page != preparePage || m.steam == nil {
		t.Fatal("подготовка должна быть доступна без профилей")
	}
}
func TestDispatchPreparationRecipe(t *testing.T) {
	r, err := loadRecipe(filepath.Join("..", "..", "prepare", "Dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if r.AppID != "2592160" || len(r.Lines) < 9000 {
		t.Fatal("неполная инструкция Dispatch")
	}
	output := map[string]bool{}
	for _, b := range r.Banks {
		for _, id := range b.Samples {
			output[id+".wav"] = true
		}
		for _, ts := range b.Timelines {
			output[ts.Original] = true
		}
		for _, w := range b.Tracks {
			output[w] = true
		}
	}
	for _, l := range r.Lines {
		parts := l.Parts
		if l.Slice != nil {
			parts = []sourceSpan{*l.Slice}
		}
		if !output[l.ID+".wav"] && len(parts) == 0 {
			t.Fatal(l.ID)
		}
		for _, part := range parts {
			if !output[part.Wav] || part.Frames <= 0 {
				t.Fatal(l.ID, part)
			}
		}
		if l.Subtitle != nil && (len(l.Subtitle.EnglishHash) != 64 || strings.TrimSpace(l.Subtitle.Key) == "") {
			t.Fatal(l.ID)
		}
	}
}

func TestPrepareMixedMonoAndStereo(t *testing.T) {
	p := newProfile(t.TempDir())
	for name, data := range map[string][]byte{"mono.wav": testPCM(1, 10, 20), "stereo.wav": testPCM(2, 1, -1, 3, -3)} {
		if err := atomicWrite(p.file(p.Paths.Original, name), data); err != nil {
			t.Fatal(err)
		}
	}
	lines := []prepareLine{{ID: "clip", MixChannels: 2, Frames: 2, Parts: []sourceSpan{{Wav: "mono.wav", Frames: 2}, {Wav: "stereo.wav", Frames: 2}}}}
	if err := extractSpans(context.Background(), p, lines); err != nil {
		t.Fatal(err)
	}
	actual, err := readWave(p.file(p.Paths.Original, "clip.wav"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := readPCM16(testPCM(2, 11, 9, 23, 17))
	if actual.channels != 2 || string(actual.samples) != string(want.samples) {
		t.Fatal(actual)
	}
}
