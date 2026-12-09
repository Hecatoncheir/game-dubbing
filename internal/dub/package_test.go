package dub

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPackAvailableWAVs(t *testing.T) {
	for _, tree := range []bool{false, true} {
		pkg := "  files:\n  - {format: wav, target: Audio/a.wav, line: Audio/a}\n  - {format: wav, target: Audio/b.wav, line: Audio/b}\n"
		name := "files"
		if tree {
			name, pkg = "tree", "  tree: translate\n"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name string, data []byte) {
				t.Helper()
				if err := atomicWrite(filepath.Join(dir, name), data); err != nil {
					t.Fatal(err)
				}
			}
			write("spec.yaml", []byte("version: 1\ngame: Test\nlines:\n- {id: Audio/a, character: alice}\n- {id: Audio/b, character: bob}\npackage:\n  archive: game.zip\n"+pkg))
			pack := func() error { return runGame(context.Background(), []string{dir, "--stage", "pack"}) }
			archive := filepath.Join(dir, "dist/game.zip")
			first, second := testPCM(1, 123), testPCM(1, 234)
			check := func(status string, want map[string][]byte) {
				t.Helper()
				if err := pack(); err != nil {
					t.Fatal(err)
				}
				p, err := readProfile(dir, "status")
				if err != nil {
					t.Fatal(err)
				}
				if err = p.inspect(context.Background()); err != nil || p.Progress.Archive != status {
					t.Fatalf("статус %s: %v", p.Progress.Archive, err)
				}
				r, err := zip.OpenReader(archive)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				n := 0
				for _, f := range r.File {
					if f.FileInfo().IsDir() {
						continue
					}
					src, err := f.Open()
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(src)
					src.Close()
					if err != nil || !bytes.Equal(data, want[f.Name]) {
						t.Fatalf("неожиданное содержимое %s: %v", f.Name, err)
					}
					n++
				}
				if n != len(want) {
					t.Fatal("не все дубли попали в архив")
				}
			}
			write("translate/Audio/a.wav", first)
			one := map[string][]byte{"Audio/a.wav": first}
			check("partial", one)
			stamp := time.Unix(1600000000, 0)
			if err := os.Chtimes(archive, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			check("partial", one)
			if info, err := os.Stat(archive); err != nil || !info.ModTime().Equal(stamp) {
				t.Fatal("актуальный частичный ZIP собран повторно", err)
			}
			write("translate/Audio/b.wav", second)
			check("ready", map[string][]byte{"Audio/a.wav": first, "Audio/b.wav": second})
			if err := os.Remove(filepath.Join(dir, "translate/Audio/a.wav")); err != nil {
				t.Fatal(err)
			}
			check("partial", map[string][]byte{"Audio/b.wav": second})
			before, err := fileDigest(archive)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "translate/Audio/b.wav")); err != nil {
				t.Fatal(err)
			}
			if err := pack(); err == nil {
				t.Fatal("создан пустой архив")
			}
			if after, err := fileDigest(archive); err != nil || after != before {
				t.Fatal("потерян последний установочный архив", err)
			}
		})
	}
}

func TestPartialBankAndOverlappingScene(t *testing.T) {
	p := newProfile(t.TempDir())
	p.Lines = []lineSpec{{ID: "one"}, {ID: "two"}}
	scene := timelineSpec{Original: "scene.wav", Clips: []timelineClip{{Line: "one", Start: 1, End: 4}, {Line: "two", Start: 3, End: 5}}}
	p.Package.Files = []packedFile{
		{Target: "used.bank", Format: "fmod-fsb5-vorbis", Samples: map[string]string{"first": "one", "second": "two"}, Timelines: map[string]timelineSpec{"dialog": scene}},
		{Target: "other.bank", Format: "fmod-fsb5-vorbis", Timelines: map[string]timelineSpec{"unused": {Original: "absent.wav", Clips: []timelineClip{{Line: "two", End: 1}}}}},
	}
	if err := atomicWrite(p.file(p.Paths.Translate, "two.wav"), testPCM(1, 1, 2)[:45]); err != nil {
		t.Fatal(err)
	}
	if needed(p, "pack") != 0 {
		t.Fatal("для повреждённой записи запрошен кодировщик")
	}
	for path, data := range map[string][]byte{p.file(p.Paths.Translate, "one.wav"): testPCM(1, 7, 8, 9), p.file(p.Paths.Original, "scene.wav"): testPCM(1, 1, 2, 3, 4, 5, 6)} {
		if err := atomicWrite(path, data); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	verified := map[string]lineState{"two": {State: "ready", Audio: "old-checksum"}}
	plan, err := p.archivePlan(ctx, verified)
	if len(plan.skipped) != 1 || !strings.Contains(plan.skipped[0], "two.wav") {
		t.Fatal("пропуск повреждённого WAV должен быть виден", plan.skipped)
	}
	if err != nil || len(plan.Files) != 1 || plan.Files[0].Target != "used.bank" || plan.workUnits() != 3 || len(plan.Files[0].Samples) != 1 || plan.Files[0].Samples["first"] != "one" {
		t.Fatal(plan, err)
	}
	if needed(p, "pack") != vorbis {
		t.Fatal("для частичного банка нужен кодировщик Vorbis")
	}
	got, _, err := p.mixTimeline(ctx, plan.Files[0].Timelines["dialog"])
	if err != nil || !bytes.Equal(got, testPCM(1, 1, 7, 8, 4, 5, 6)) {
		t.Fatal("в пересечении должен звучать исходный диалог", err)
	}
	if !strings.Contains(archiveLabel(plan.status(2)), "част") {
		t.Fatal("нет отметки о частичной озвучке")
	}
}

func TestArchiveSkipsInvalidWAVsAndTemporaryFiles(t *testing.T) {
	for _, tree := range []string{"", "translate", "install"} {
		t.Run("tree="+tree, func(t *testing.T) {
			p := newProfile(t.TempDir())
			p.Package = packageSpec{Archive: "dub.zip", Tree: tree}
			dir := p.Paths.Translate
			if tree != "" {
				dir = tree
			}
			good := testPCM(2, 1, 2, 3, 4)
			for id, data := range map[string][]byte{"ep/good": good, "ep/empty": {}, "ep/bad": []byte("не WAV"), "ep/truncated": good[:len(good)-2], "ep/.dub-12345/synth": good} {
				if err := atomicWrite(p.file(dir, id+".wav"), data); err != nil {
					t.Fatal(err)
				}
				p.Lines = append(p.Lines, lineSpec{ID: id})
				if tree == "" {
					p.Package.Files = append(p.Package.Files, packedFile{Format: "wav", Target: id + ".wav", Line: id})
				}
			}
			if err := atomicWrite(p.file(dir, "ep/.write-1234"), good); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if err := p.pack(ctx, ""); err != nil {
				t.Fatal(err)
			}
			path := p.file(p.Paths.Dist, p.Package.Archive)
			z, err := zip.OpenReader(path)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, f := range z.File {
				if !f.FileInfo().IsDir() {
					names = append(names, f.Name)
				}
			}
			z.Close()
			if len(names) != 1 || names[0] != "ep/good.wav" {
				t.Fatal(names)
			}
			before, err := fileDigest(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p.file(dir, "ep/good.wav")); err != nil {
				t.Fatal(err)
			}
			if err := p.pack(ctx, ""); err == nil {
				t.Fatal("опубликован пустой архив")
			}
			if got, err := fileDigest(path); err != nil || got != before {
				t.Fatal("потерян прежний ZIP", err)
			}
		})
	}
}
