package dub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"game-dubbing/internal/poe2"
)

func TestPoE2Recipe(t *testing.T) {
	r, err := loadRecipe(filepath.Join("..", "..", "prepare", "PathOfExile2.json"))
	if err != nil || r.Format != poe2.Format || r.AppID != "2694490" || r.Profile != "PoE2-Act1" {
		t.Fatal(r, err)
	}
	p := newProfile(t.TempDir())
	p.Game, p.Version = "Demo", 1
	p.Lines = []lineSpec{{ID: "a", Character: "test"}, {ID: "b", Character: "test"}}
	p.characterDefaults()
	const base = "audio/dialogue/4.0/npc/part1/act1/test/"
	f := packedFile{Format: poe2.Format, Target: poe2.IndexPath, SourceHash: strings.Repeat("a", 64), Samples: map[string]string{base + "a.ogg": "a", base + "b.ogg": "b"}}
	p.Package = packageSpec{Archive: "Demo.zip", Files: []packedFile{f}}
	if err = p.validate("build"); err != nil {
		t.Fatal(err)
	}
	sel := p.selectPackage(func(id string) bool { return id == "b" })
	if len(sel.Files) != 1 || len(sel.Files[0].Samples) != 1 || sel.Files[0].Samples[base+"b.ogg"] != "b" {
		t.Fatal(sel)
	}
	if err = atomicWrite(filepath.Join(p.root, poe2.IndexPath), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err = p.checkPoE2Source(p.root, f); err == nil {
		t.Fatal("пропущена смена версии")
	}
	f.Samples["../other.ogg"] = "b"
	if p.validate("build") == nil {
		t.Fatal("недопустимый путь")
	}
}

func TestPoE2VorbisRoundTrip(t *testing.T) {
	p := newProfile(t.TempDir())
	sample := testPCM(1, make([]int16, 48000)...)
	for _, dir := range []string{p.Paths.Translate, p.Paths.Original} {
		if err := atomicWrite(p.file(dir, "clip.wav"), sample); err != nil {
			t.Fatal(err)
		}
	}
	ogg, err := p.encodePoE2(context.Background(), "clip", 5)
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := decodePoE2(ogg)
	if err != nil {
		t.Fatal(err)
	}
	if pcm.channels != 1 || pcm.frames() != 48000 {
		t.Fatal("изменился формат дорожки")
	}
	if err = os.WriteFile(p.file(p.Paths.Translate, "clip.wav"), testPCM(1, make([]int16, 24000)...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = p.encodePoE2(context.Background(), "clip", 5); err == nil {
		t.Fatal("неверная длительность")
	}
}
