package dub

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/models"
)

func linkedDubFixture(t *testing.T) (dubbingMCP, string, []byte, []byte) {
	t.Helper()
	root := t.TempDir()
	game := filepath.Join(root, "Example")
	var spec strings.Builder
	spec.WriteString("version: 1\ngame: Повторы\nlines:\n")
	ids := []string{"one", "two", "long", "punctuation", "other"}
	for _, id := range ids {
		name := "hero"
		if id == "other" {
			name = "other"
		}
		fmt.Fprintf(&spec, "  - {id: %s, character: %s}\n", id, name)
	}
	spec.WriteString("package:\n  archive: дубль.zip\n  files:\n")
	for _, id := range ids {
		fmt.Fprintf(&spec, "    - {format: wav, target: %s.wav, line: %s}\n", id, id)
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := atomicWrite(filepath.Join(game, name), data); err != nil {
			t.Fatal(err)
		}
	}
	write("spec.yaml", []byte(spec.String()))
	sine := func(frames int, strength float64) []byte {
		samples := make([]int16, frames)
		for i := range samples {
			samples[i] = int16(strength * math.Sin(2*math.Pi*180*float64(i)/8000))
		}
		return testPCM(1, samples...)
	}
	orig, prior := sine(8000, 1000), sine(8000, 1800)
	for _, id := range ids {
		oldText := "Ст+арый текст."
		if id == "punctuation" {
			oldText = "Ст+арый текст?"
		}
		source := orig
		if id == "long" {
			source = sine(12000, 1000)
		}
		write("original/"+id+".wav", source)
		write("translate_text/"+id+".txt", []byte(oldText))
		write("translate_text_for_dub/"+id+".txt", []byte(oldText))
		write("translate/"+id+".wav", prior)
	}
	return dubbingMCP{root}, game, prior, sine(8000, 3000)
}

func TestSaveLinkedDubTextLeavesRecordings(t *testing.T) {
	ctx := context.Background()
	api, root, audio, _ := linkedDubFixture(t)
	game := filepath.Base(root)
	p, err := api.profile(game)
	if err != nil {
		t.Fatal(err)
	}
	l, err := p.findLine("one")
	if err != nil {
		t.Fatal(err)
	}
	base, _, err := p.takeBasis(l)
	if err != nil {
		t.Fatal(err)
	}
	args := dubTextArg{game, l.ID, "Новый текст.", signature(base)}
	result, err := api.saveDubText(ctx, args)
	if err != nil || !slices.Equal(result["updated_ids"].([]string), []string{"one", "two", "long"}) {
		t.Fatal(result, err)
	}
	for _, id := range result["updated_ids"].([]string) {
		txt, err := readTextFile(p.file(p.Paths.DubText, id+".txt"))
		if err != nil || txt != args.Text {
			t.Fatal(id, txt, err)
		}
		wav, err := os.ReadFile(p.file(p.Paths.Translate, id+".wav"))
		if err != nil || !bytes.Equal(wav, audio) {
			t.Fatalf("%s: текущая запись изменилась при сохранении текста", id)
		}
	}
	if _, err := api.saveDubText(ctx, args); err == nil {
		t.Fatal("принята устаревшая правка текста")
	}
	p, err = api.profile(game)
	if err != nil || p.Progress.Lines["two"].State != "pending_dub" {
		t.Fatal("ожидается переозвучка", err)
	}
}

func TestAcceptLinkedTakeFitsOriginals(t *testing.T) {
	ctx := context.Background()
	api, root, old, sample := linkedDubFixture(t)
	game := filepath.Base(root)
	p, err := api.profile(game)
	if err != nil {
		t.Fatal(err)
	}
	l, err := p.findLine("one")
	if err != nil {
		t.Fatal(err)
	}
	basis, _, err := p.takeBasis(l)
	if err != nil {
		t.Fatal(err)
	}
	take := reviewTake{ID: l.ID, Text: "Новый текст.", Spoken: "Новый текст.", Audio: textDigest(sample), Basis: &basis, Engine: models.Piper, Speed: 1}
	if err := atomicWrite(p.stagedTake(take), sample); err != nil {
		t.Fatal(err)
	}
	key := signature(take)
	if err := writeTake(p.reviewPath(l.ID, "mcp/"+key+".json"), take); err != nil {
		t.Fatal(err)
	}
	result, err := api.selectTake(ctx, choiceArg{Game: game, ID: l.ID, Take: key, Revision: signature(basis), Propagate: true})
	if err != nil || !slices.Equal(result["updated_ids"].([]string), []string{"one", "two", "long"}) {
		t.Fatal(result, err)
	}
	for _, id := range []string{"one", "two", "long", "punctuation", "other"} {
		txt, err := readTextFile(p.file(p.Paths.DubText, id+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		path := p.file(p.Paths.Translate, id+".wav")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		switch id {
		case "one", "two":
			if txt != take.Text || !bytes.Equal(data, sample) {
				t.Fatal(id, txt, "дубль не скопирован")
			}
		case "long":
			pcm, err := readPCM16(data)
			if err != nil || txt != take.Text || pcm.frames() != 12000 || bytes.Equal(data, old) {
				t.Fatal(id, txt, "дубль не подогнан", err, pcm.frames())
			}
		default:
			if txt == take.Text || !bytes.Equal(data, old) {
				t.Fatal(id, "обновлена несовпадающая реплика")
			}
		}
	}
}
