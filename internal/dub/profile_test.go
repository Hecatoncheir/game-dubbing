package dub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"game-dubbing/internal/activity"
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

func TestExistingTranslationHasPriority(t *testing.T) {
	old := lineState{TranslationSource: signature("Hello"), GeneratedText: signature("Привет")}
	for _, tc := range []struct {
		translation      string
		ready, automatic bool
	}{
		{"Привет", true, true},
		{"Пока!", true, false},
		{"", false, false},
	} {
		s := translationState(tc.translation, "Официальная строка", old)
		if s.Translated != tc.ready || (s.GeneratedText != "") != tc.automatic {
			t.Errorf("%q: неожиданное состояние %+v", tc.translation, s)
		}
	}
}

func TestCharacterDefaults(t *testing.T) {
	p := profile{spec: spec{Lines: []lineSpec{{ID: "ep/intro", Character: "a"}, {ID: "ep/reply", Character: "b"}, {ID: "ep/end", Character: "a"}}}}
	p.characterDefaults()
	if len(p.Characters) != 2 || p.Characters["a"].Reference != "ep/intro.wav" || p.Characters["b"].Fingerprint != "b/fingerprint.json" {
		t.Fatal(p.Characters)
	}
	p.Characters = map[string]character{"a": {Reference: "samples/a.wav", Fingerprint: "first.json"}}
	p.characterDefaults()
	if len(p.Characters) != 1 || p.Characters["a"].Reference != "samples/a.wav" || p.Characters["a"].Fingerprint != "first.json" {
		t.Fatal(p.Characters)
	}
}

func TestCachedDubMustMatchPreparedWords(t *testing.T) {
	p := &profile{root: t.TempDir(), spec: spec{Paths: gamePaths{Original: "original", OriginalText: "original_text", TranslateText: "translate_text", DubText: "translate_text_for_dub", Translate: "translate"}}}
	l := lineSpec{ID: "one", Character: "hero"}
	p.voices = map[string]characterFiles{"hero": {vector: []float32{1}}}
	const text = "Давайте, соберитесь.\n"
	for path, data := range map[string]string{"original/one.wav": "оригинал", "translate_text/one.txt": text, "translate_text_for_dub/one.txt": text, "translate/one.wav": "дубль"} {
		if err := atomicWrite(filepath.Join(p.root, path), []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	old := p.inspectLine(l, lineState{})
	old.Audio, _ = fileDigest(p.file(p.Paths.Translate, "one.wav"))
	for _, spoken := range []string{"Давайте, соберитесь, пожалуйста.\n", text} {
		path := p.file(p.Paths.Translate, "one.txt")
		if err := atomicWrite(path, []byte(spoken)); err != nil {
			t.Fatal(err)
		}
		old.Words, _ = fileDigest(path)
		got := p.inspectLine(l, old)
		if !got.Translated || (got.State == "ready") != (spoken == text) {
			t.Errorf("произнесено %q: состояние %+v", spoken, got)
		}
	}
	if err := os.Remove(p.file(p.Paths.Translate, "one.wav")); err != nil {
		t.Fatal(err)
	}
	if got := p.inspectLine(l, old); got.State != "pending_dub" || !got.Adapted {
		t.Fatalf("после удаления WAV нужна только озвучка: %+v", got)
	}
}

func TestPronunciationsMatchWholeWords(t *testing.T) {
	p := profile{spec: spec{Pronunciations: map[string]string{"40%": "сорок процентов", "Ralph's": "Ральфс", "VAND-GO": "Ванд-Го"}}}
	if got := p.spokenText("VAND-GO, 40% в Ralph's. 140%?"); got != "Ванд-Го, сорок процентов в Ральфс. 140%?" {
		t.Fatal(got)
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

func TestSpeechStagesResumePreparedLine(t *testing.T) {
	for _, tc := range []struct {
		stage string
		want  []string
	}{
		{"build", []string{audioStage + "/hero · s/one", adaptStage + "/hero · s/two"}},
		{"adapt", []string{adaptStage + "/hero · s/two"}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			root := t.TempDir()
			spec := strings.Replace(exampleSpec, "package:", "  - {id: s/two, character: hero}\npackage:", 1)
			spec += "    - {format: wav, target: Audio/two.wav, line: s/two}\n"
			for path, content := range map[string]string{
				"spec.yaml": spec, "original/s/one.wav": "образец", "original/s/two.wav": "образец",
				"translate_text/s/one.txt": "Раз", "translate_text/s/two.txt": "Два",
				"translate_text_for_dub/s/one.txt": "Раз",
			} {
				if err := atomicWrite(filepath.Join(root, path), []byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			p, err := readProfile(root, tc.stage)
			if err != nil {
				t.Fatal(err)
			}
			p.inspect(context.Background())
			// Обе операции завершатся ошибкой до загрузки моделей.
			t.Setenv("PATH", t.TempDir())
			var started []string
			ctx := activity.Observe(context.Background(), func(e activity.Event) {
				if e.Item != "" {
					started = append(started, e.Stage+"/"+e.Item)
				}
			})
			if err := p.processSpeech(ctx, tc.stage); err == nil {
				t.Fatal("ожидалась ошибка подготовки образцов")
			}
			if !slices.Equal(started, tc.want) {
				t.Fatalf("запущены %v, ожидались %v", started, tc.want)
			}
		})
	}
}

func TestTranscriptOwnership(t *testing.T) {
	p := profile{spec: spec{SourceLanguage: "en", Progress: progress{Transcripts: map[string]transcriptState{"line": {Text: signature("Hi"), Audio: "old", Language: "en"}}}}}
	for _, tc := range []struct {
		source, hash string
		want         bool
	}{
		{"", "new", true},
		{"Hi", "old", false},
		{"Hi", "new", true},
		{"Hello!", "new", false},
	} {
		if got := p.needsTranscript("line", tc.source, tc.hash); got != tc.want {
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
	p.inspect(context.Background())
	if p.Progress.Total != 0 || p.Progress.Percent != 0 || p.Characters["hero"].Fingerprint != "hero/fingerprint.json" {
		t.Fatal(p.Progress)
	}
	if _, err := readProfile(root, "build"); err == nil {
		t.Fatal("неполный профиль принят для упаковки")
	}
}
