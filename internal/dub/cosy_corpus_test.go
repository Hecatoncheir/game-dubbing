package dub

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCosyValidationAndEpisodeSelection(t *testing.T) {
	ids := []string{"chapter/a", "chapter/b", "shared/c", "shared/d", "intro/e"}
	if got := spreadClips(ids); !slices.Equal(got, []string{"chapter/a", "shared/c", "intro/e", "chapter/b", "shared/d"}) {
		t.Fatal(got)
	}
	old := []corpusRow{{SHA: "z", Text: "Old control", Validation: true}}
	rows := make([]corpusRow, 800)
	for i := range rows {
		rows[i] = corpusRow{SHA: signature(i), Text: "phrase"}
	}
	rows[799] = old[0]
	if !assignValidation(rows, old) {
		t.Fatal("не сохранился контроль")
	}
	count := 0
	for _, r := range rows {
		if r.Validation {
			count++
		}
	}
	if count != 30 || !rows[799].Validation {
		t.Fatal(count)
	}
	rows[799].Text = "Changed"
	if assignValidation(rows, old) {
		t.Fatal("изменился текст контрольной записи")
	}
	if !repeatedSpeech("we really need to go back to that big red house right now", map[string]bool{"we really need to go back to the big red house right now": true}) {
		t.Fatal("почти одинаковые дубли")
	}
	if normalizedSpeech("我們走吧") != "我 們 走 吧" || normalizedSpeech("You're ready!") != "you are ready" {
		t.Fatal("нормализация исходного текста")
	}
	bad := map[string]bool{}
	markOverlaps([]timelineClip{{Line: "one", Start: 5, End: 8}, {Line: "two", Start: 6, End: 9}, {Line: "three", Start: 9, End: 12}}, bad)
	if !bad["one"] || !bad["two"] || bad["three"] {
		t.Fatal(bad)
	}
}

func TestCosyFullBuildWithNoPendingAudioAndExistingAdapters(t *testing.T) {
	p := newProfile(t.TempDir())
	p.engine = cosyVoice
	if !p.needsAdapters("build") || p.needsAdapters("render") {
		t.Fatal("полная сборка должна готовить LoRA и при готовых WAV")
	}
	p.Characters = map[string]character{"hero": {Reference: "hero.wav"}}
	p.Progress.Transcripts = map[string]transcriptState{}
	ctx := withEngine(context.Background(), cosyVoice)
	// Берём данные только из профиля донора. В дереве чужой игры нет привязки к Dispatch.
	for i := range 31 {
		id := filepath.Join("cut", signature(i))
		wav := pcm16{rate: 8000, channels: 1, samples: make([]byte, 32000)}
		wav.samples[0] = byte(i)
		if err := writePCM(p.file(p.Paths.Original, id+".wav"), wav); err != nil {
			if err = os.MkdirAll(p.file(p.Paths.Original, "cut"), 0755); err != nil {
				t.Fatal(err)
			}
			if err = writePCM(p.file(p.Paths.Original, id+".wav"), wav); err != nil {
				t.Fatal(err)
			}
		}
		p.Lines = append(p.Lines, lineSpec{ID: id, Character: "hero"})
	}
	old := adapterState{Input: signature("old"), Clips: 24, Seconds: 65, AdapterSHA: textDigest([]byte("previous"))}
	if err := atomicWrite(p.adapterFile("hero", old.Input), []byte("previous")); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(p.adapterDir("hero"), "state.json")
	if err := saveJSON(state, old); err != nil {
		t.Fatal(err)
	}
	if err := p.collectCorpora(ctx, improveReady, "hero"); err != nil {
		t.Fatal(err)
	}
	key := p.corpora["hero"].key
	cache := p.file(".game-dubbing", "cosy-corpora/hero")
	if err := saveJSON(filepath.Join(cache, "ranking.json"), map[string]any{"Key": key, "IDs": []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareStageAdapters(ctx, "build", nil); err != nil {
		t.Fatal(err)
	}
	var result adapterState
	if err := readJSON(state, &result); err != nil || result.Check == nil || result.Check.Input != key || result.Check.Weights != old.AdapterSHA {
		t.Fatal(result.Check, err)
	}
	if got := p.takeAdapter("hero"); got != p.adapterFile("hero", old.Input) {
		t.Fatal(got)
	}
	if err := os.Remove(filepath.Join(cache, "ranking.json")); err != nil {
		t.Fatal(err)
	}
	// После нового открытия профиля пропускается даже обход заголовков WAV.
	p = &profile{root: p.root, spec: p.spec, engine: cosyVoice}
	if err := p.collectCorpora(ctx, improveReady); err != nil || len(p.corpora) != 0 || !p.cosyChecked("hero") {
		t.Fatal("повторный отбор проверенных реплик", err)
	}
	if needed(p, "build")&training != 0 {
		t.Fatal("для пропущенной проверки запрошено окружение обучения")
	}
	if err := p.prepareStageAdapters(ctx, "build", nil); err != nil {
		t.Fatal(err)
	}
	// Изменение русского дубля не влияет на отбор оригиналов.
	if err := atomicWrite(p.file(p.Paths.Translate, p.Lines[0].ID+".wav"), []byte("новый дубль")); err != nil {
		t.Fatal(err)
	}
	if err := p.collectCorpora(ctx, improveReady); err != nil || len(p.corpora) != 0 {
		t.Fatal("русский дубль изменил отметку", err)
	}
	if err := atomicWrite(p.file(p.Paths.OriginalText, p.Lines[0].ID+".txt"), []byte("New transcript")); err != nil {
		t.Fatal(err)
	}
	if err := p.collectCorpora(ctx, improveReady); err != nil || p.corpora["hero"].key == key || p.cosyChecked("hero") {
		t.Fatal("новый исходный текст не открыл проверку", err)
	}
	// Отменённая проверка не заменяет прежнюю отметку.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.saveCosyCheck(canceled, "hero", result, p.corpora["hero"].key, "прервано"); err != context.Canceled {
		t.Fatal(err)
	}
	if err := readJSON(state, &result); err != nil || result.Check.Input != key {
		t.Fatal(result.Check, err)
	}
}

func TestCosyUpgradeMigratesPreviousResults(t *testing.T) {
	for _, won := range []bool{false, true} {
		p := newProfile(t.TempDir())
		ctx := withEngine(context.Background(), cosyVoice)
		p.engine = cosyVoice
		p.Characters = map[string]character{"hero": {Reference: "ref.wav"}}
		if err := atomicWrite(p.file(p.Paths.OriginalText, "ref.txt"), []byte("Voice sample")); err != nil {
			t.Fatal(err)
		}
		if err := p.indexCorpora(ctx); err != nil {
			t.Fatal(err)
		}
		c := p.corpora["hero"]
		weights := []byte("weights")
		s := adapterState{Input: signature("legacy"), AdapterSHA: textDigest(weights), Clips: 32, Seconds: 92}
		reason := "сохранена прежняя LoRA по результатам проверки"
		if won {
			s.Input = c.legacyKey
		} else if err := saveJSON(p.file(".game-dubbing", "cosy-corpora/hero/last-check.json"), corpusCheck{c.legacyKey, s.AdapterSHA, 31, reason}); err != nil {
			t.Fatal(err)
		}
		if err := atomicWrite(p.adapterFile("hero", s.Input), weights); err != nil {
			t.Fatal(err)
		}
		if err := saveJSON(filepath.Join(p.adapterDir("hero"), "state.json"), s); err != nil {
			t.Fatal(err)
		}
		if err := p.improveCosy(ctx, "hero"); err != nil {
			t.Fatal(err)
		}
		check := p.adapters["hero"].Check
		if !p.cosyChecked("hero") || check.Input != c.key || (!won && check.Result != reason) {
			t.Fatal(check)
		}
		if err := p.collectCorpora(ctx, improveReady); err != nil || len(p.corpora) != 0 {
			t.Fatal(p.corpora, err)
		}
		p.Lines = append(p.Lines, lineSpec{ID: "new", Character: "hero"})
		if err := os.MkdirAll(p.file(p.Paths.Original, ""), 0755); err != nil {
			t.Fatal(err)
		}
		if err := writePCM(p.file(p.Paths.Original, "new.wav"), pcm16{rate: 8000, channels: 1, samples: make([]byte, 32000)}); err != nil {
			t.Fatal(err)
		}
		if err := p.collectCorpora(ctx, improveReady); err != nil || !p.needsCosyUpgrade("hero") || len(p.corpora["hero"].clips) != 1 {
			t.Fatal("не учтена новая реплика", err)
		}
	}
}
