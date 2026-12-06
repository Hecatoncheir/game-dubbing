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
	prompts := fieldReplies(t, "stress", `{"stress":"2"}`, `{"stress":"1"}`)
	text := "Дверной замок. Старинный Замок."
	want := "Дверной зам+ок. Старинный З+амок."
	for i := 0; i < 2; i++ {
		got, err := v.contextStress(context.Background(), text, "lock; castle")
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if len(*prompts) != 2 || !strings.Contains((*prompts)[0], "Дверной ⟦замок⟧") || !strings.Contains((*prompts)[1], "Старинный ⟦Замок⟧") {
		t.Fatal(*prompts)
	}
	for _, text := range []string{"Супер! Ты прирождённый мастер!", "Дверной зам+ок"} {
		got, err := v.contextStress(context.Background(), text, "")
		if err != nil || got != text {
			t.Fatal(got, err)
		}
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
	fieldReplies(t, "stress", `{"stress":"0"}`, `{"stress":"произвольный текст"}`)
	if _, err := chooseStress(context.Background(), "⟦замок⟧", "⟦замок⟧", "", []string{"з+амок", "зам+ок"}); err == nil {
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
