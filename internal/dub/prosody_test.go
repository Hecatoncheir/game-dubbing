package dub

import (
	"archive/zip"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStressByOccurrence(t *testing.T) {
	v := testReadingFrontend()
	v.dictionary = map[string]pronunciation{}
	v.variants = map[string]map[string]pronunciation{}
	v.addPronunciation("замок", pronunciation{1, "z a1 m o0 k"})
	v.addPronunciation("замок", pronunciation{0.96, "z a0 m o1 k"})
	v.addPronunciation("замок", pronunciation{0.5, "z a0 m o1 k"})
	v.addPronunciation("мастер", pronunciation{1, "m a1 s tj e0 r"})
	for _, ph := range strings.Fields("z a1 a0 m o1 o0 k") {
		if _, ok := v.ids[ph]; !ok {
			v.ids[ph] = int64(len(v.ids) + 1)
		}
	}
	var contexts []string
	resolve := func(_ context.Context, before, word, after string, _ map[string]pronunciation) (string, error) {
		contexts = append(contexts, strings.TrimSpace(before+word+after))
		if strings.Contains(before, "Дверной") {
			return "зам+ок", nil
		}
		return "з+амок", nil
	}
	text := "Дверной замок. Старинный Замок. Мастер. Дверной зам+ок."
	want := "Дверной зам+ок. Старинный З+амок. М+астер. Дверной зам+ок."
	got, err := v.markStress(context.Background(), text, resolve)
	if err != nil || got != want || !slices.Equal(contexts, []string{"Дверной замок", "Старинный замок"}) {
		t.Fatal(got, contexts, err)
	}
	got, err = v.markStress(context.Background(), got, nil)
	if err != nil || got != want {
		t.Fatal(got, err)
	}
	lock, err := v.encode("зам+ок")
	if err != nil {
		t.Fatal(err)
	}
	castle, err := v.encode("з+амок")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(lock.features, castle.features) || !slices.Equal(lock.tokens, castle.tokens) {
		t.Fatal("ударение должно менять фонемы при тех же токенах BERT")
	}
}

func TestStressRejectsInvalidChoice(t *testing.T) {
	v := testReadingFrontend()
	v.dictionary = map[string]pronunciation{}
	v.variants = map[string]map[string]pronunciation{}
	v.addPronunciation("замок", pronunciation{1, "z a1 m o0 k"})
	v.addPronunciation("замок", pronunciation{1, "z a0 m o1 k"})
	_, err := v.markStress(context.Background(), "замок", func(context.Context, string, string, string, map[string]pronunciation) (string, error) {
		return "другое", nil
	})
	if err == nil {
		t.Fatal("принят ответ вне словаря")
	}
}

func TestRhythmMatchesPausesAndPreservesBudget(t *testing.T) {
	ref := phrasing{span{345, 3162}, []span{{1825, 2022}}}
	dub := phrasing{span{600, 3450}, []span{{1200, 1800}}}
	src, dst := matchPhrases(ref, dub, "A perfect dispatch! You are a natural!", "Супер! Ты прирождённый мастер!", 1000)
	if len(src) != 2 || len(dst) != 2 || dst[1].start-dst[0].end != 197 {
		t.Fatal(src, dst)
	}
	size := balanceSpeech(src, dst)
	if size[0]+size[1] != 2620 || size[0] <= src[0].length() || size[0] >= dst[0].length() || size[1] <= 0 {
		t.Fatal(size)
	}
	unchanged := balanceSpeech(src, src)
	if unchanged[0] != 600 || unchanged[1] != 1650 {
		t.Fatal(unchanged)
	}
	a, b := matchPhrases(ref, dub, "One.", "Раз! Два!", 1000)
	if len(a) != 1 || len(b) != 1 {
		t.Fatal(a, b)
	}
}

func TestZipContainsOnlyGameTargets(t *testing.T) {
	p := shutdownProfile(t)
	wav := p.file(p.Paths.Translate, "s/one.wav")
	for _, name := range []string{wav, p.file(p.Paths.Translate, "s/one.txt"), p.file(p.Paths.Translate, "s/unused.wav"), p.file(p.Paths.DubText, "s/one.txt")} {
		if err := atomicWrite(name, []byte("звук или рабочий файл")); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.pack(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(filepath.Join(p.root, p.Paths.Dist, p.Package.Archive))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != 1 || z.File[0].Name != "Audio/one.wav" {
		t.Fatal(z.File)
	}

}

func TestFinalEllipsisHasSeparatePauseFromFollowingComma(t *testing.T) {
	// Две выраженные паузы в оригинале, одна в переводе. При подсчёте
	// положения фразы тишина не должна увеличивать долю произнесённых слов.
	original := phrasing{span{0, 7700}, []span{{3300, 4800}, {5600, 6800}}}
	dub := phrasing{span{0, 5300}, []span{{3400, 3700}}}
	english := "Every day you go through the list... and then, you stop."
	russian := "Ты каждый день читаешь список. А потом молчишь."
	a, b, ok := finalEllipsisGap(original, dub, english, russian, 1000)
	if !ok || a != original.pauses[0] || b != dub.pauses[0] {
		t.Fatal(a, b, ok)
	}
	for _, text := range []string{"Ты каждый день читаешь список и потом молчишь.", ""} {
		if _, _, ok := finalEllipsisGap(original, dub, english, text, 1000); ok {
			t.Fatal(text)
		}
	}
}
