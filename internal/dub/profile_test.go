package dub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const exampleSpec = `version: 1
game: Пример
characters:
  hero: {reference: s/one.wav, fingerprint: hero.json}
lines:
  - {id: s/one, character: hero}
package:
  archive: example.zip
  files:
    - {format: wav, target: Audio/one.wav, line: s/one}
`

func TestGamePaths(t *testing.T) {
	for _, tc := range []struct{ name, paths, text, audio string }{
		{"default", "", "translate_text", "translate"},
		{"custom", "paths: {translate_text: texts/ru, translate: sound/ru}", "texts/ru", "sound/ru"},
		{"legacy", "paths: {translate: translate, dub: dub}", "translate", "dub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "spec.yaml"), []byte(exampleSpec+tc.paths), 0600); err != nil {
				t.Fatal(err)
			}
			p, err := readProfile(root, "build")
			if err != nil {
				t.Fatal(err)
			}
			if p.Paths.TranslateText != tc.text || p.Paths.Translate != tc.audio {
				t.Fatalf("получены пути для текста %q и WAV %q", p.Paths.TranslateText, p.Paths.Translate)
			}
		})
	}
}

func TestTranslationAfterOriginalEdit(t *testing.T) {
	old := lineState{TranslationSource: signature("Hello"), GeneratedText: signature("Привет")}
	for _, tc := range []struct {
		original, translation string
		ready, automatic      bool
	}{
		{"Hello", "Привет", true, true},
		{"Goodbye", "Привет", false, true},
		{"Goodbye", "Пока!", true, false},
		{"Goodbye", "", false, false},
	} {
		s := translationState(tc.original, tc.translation, "", old)
		if s.Translated != tc.ready || (s.GeneratedText != "") != tc.automatic {
			t.Errorf("%q, %q: неожиданное состояние %+v", tc.original, tc.translation, s)
		}
	}
}

func TestCharacterDefaults(t *testing.T) {
	p := profile{spec: spec{Lines: []lineSpec{{ID: "ep/intro", Character: "a"}, {ID: "ep/reply", Character: "b"}, {ID: "ep/end", Character: "a"}}}}
	p.characterDefaults()
	if len(p.Characters) != 2 || p.Characters["a"].Reference != "ep/intro.wav" || p.Characters["b"].Fingerprint != "b.json" {
		t.Fatal(p.Characters)
	}
	p.Characters = map[string]character{"a": {Reference: "samples/a.wav", Fingerprint: "first.json"}}
	p.characterDefaults()
	if len(p.Characters) != 1 || p.Characters["a"].Reference != "samples/a.wav" || p.Characters["a"].Fingerprint != "first.json" {
		t.Fatal(p.Characters)
	}
}

func TestPreparationBarriers(t *testing.T) {
	for _, stage := range []string{"voices", "text"} {
		t.Run(stage, func(t *testing.T) {
			root := t.TempDir()
			spec := exampleSpec
			spec = strings.Replace(spec, "package:", "  - {id: s/two, character: hero}\npackage:", 1)
			spec += "    - {format: wav, target: Audio/two.wav, line: s/two}\n"
			if stage == "voices" {
				spec = strings.Replace(spec, "characters:\n", "characters:\n  absent: {reference: absent.wav}\n", 1)
			}
			put := func(path string, data []byte) {
				t.Helper()
				if err := atomicWrite(filepath.Join(root, path), data); err != nil {
					t.Fatal(err)
				}
			}
			put("spec.yaml", []byte(spec))
			put("original/s/one.wav", []byte("образец"))
			digest, _ := fileDigest(filepath.Join(root, "original/s/one.wav"))
			v := make([]float32, 256)
			v[0] = 1
			fp, _ := json.Marshal(voicePrint{encoderSHA, digest, v})
			put("characters/hero.json", fp)
			put("translate_text/s/one.txt", []byte("Готовый перевод"))
			err := processGame(context.Background(), root, "build", "")
			if err == nil {
				t.Fatal("ожидалась ошибка подготовки")
			}
			p, err := readProfile(root, "build")
			if err != nil {
				t.Fatal(err)
			}
			if stage == "voices" && p.Progress.Characters["absent"] != "blocked" {
				t.Fatal(p.Progress.Characters)
			}
			if stage == "text" && p.Progress.Lines["s/two"].State != "blocked" {
				t.Fatal(p.Progress.Lines)
			}
			for _, path := range []string{"translate/s/one.wav", "dist/example.zip"} {
				if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
					t.Fatalf("неожиданный файл %s", path)
				}
			}
			for _, path := range p.Paths.dirs() {
				if st, err := os.Stat(filepath.Join(root, path)); err != nil || !st.IsDir() {
					t.Fatal(path, err)
				}
			}
		})
	}
}

func TestTranscriptOwnership(t *testing.T) {
	p := profile{spec: spec{SourceLanguage: "en", Progress: progress{Transcripts: map[string]transcriptState{"line": {Text: signature("Hi"), Audio: "old", Language: "en"}}}}}
	for _, tc := range []struct {
		source, translated, hash string
		old                      lineState
		want                     bool
	}{
		{"", "", "new", lineState{}, true},
		{"", "Привет", "new", lineState{}, false},
		{"", "Привет", "new", lineState{GeneratedText: signature("Привет")}, true},
		{"Hi", "Привет", "old", lineState{}, false},
		{"Hi", "Привет", "new", lineState{}, true},
		{"Hello!", "Привет", "new", lineState{}, false},
	} {
		if got := p.needsTranscript("line", tc.source, tc.translated, tc.hash, tc.old); got != tc.want {
			t.Error(tc, got)
		}
	}
}

func TestCastBeforeLines(t *testing.T) {
	root := t.TempDir()
	const cast = "version: 1\ngame: Пример\ncharacters: {hero: {reference: samples/hero.wav}}\n"
	if err := atomicWrite(filepath.Join(root, "spec.yaml"), []byte(cast)); err != nil {
		t.Fatal(err)
	}
	p, err := readProfile(root, "characters")
	if err != nil {
		t.Fatal(err)
	}
	p.inspect()
	if p.Progress.Total != 0 || p.Progress.Percent != 0 || p.Characters["hero"].Fingerprint != "hero.json" {
		t.Fatal(p.Progress)
	}
	if _, err := readProfile(root, "build"); err == nil {
		t.Fatal("неполный профиль принят для упаковки")
	}
}
