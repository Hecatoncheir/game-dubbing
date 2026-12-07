package dub

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestQwenTextPreservesStress(t *testing.T) {
	var p profile
	p.Pronunciations = map[string]string{"NPC": "энпис+и"}
	text := "Дверной зам+ок и з+амок. Гонд+он! +Оба, всё, уже́, NPC, C++ и 2+3."
	want := "Дверной замОк и зАмок. гондОн! Оба, всё, ужЕ, энписИ, C++ и 2+3"
	if got := qwenPrompt(p.spokenText(text)); got != want {
		t.Fatalf("Qwen получит %q, ожидалось %q", got, want)
	}
}

func TestManualWaterStress(t *testing.T) {
	v := testReadingFrontend()
	v.dictionary = map[string]pronunciation{}
	v.variants = map[string]map[string]pronunciation{}
	v.addPronunciation("воды", pronunciation{1, "v o1 d y0"})
	v.addPronunciation("воды", pronunciation{0.9, "v o0 d y1"})
	for _, ph := range strings.Fields("v o1 o0 d y0 y1") {
		v.ids[ph] = int64(len(v.ids) + 1)
	}
	for _, txt := range []string{"Просили меньше вод+ы!", "Просили меньше водЫ!"} {
		got, err := v.markStress(context.Background(), txt, nil)
		if err != nil || got != txt || qwenPrompt(got) != "Просили меньше водЫ!" {
			t.Fatalf("подготовка %q: %q, %v", txt, got, err)
		}
	}
	encode := func(text string) voskSequence {
		t.Helper()
		seq, err := v.encode(text)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	got, want, other := encode("водЫ"), encode("вод+ы"), encode("в+оды")
	if !slices.Equal(got.features, want.features) || slices.Equal(got.features, other.features) {
		t.Fatal("Vosk должен читать ручное ударение на последнем слоге")
	}
	for _, token := range []string{"Окна", "ВОДЫ", "АУ", "КамАЗ", "OpenAI"} {
		if withCapitalStress(token) != token {
			t.Fatalf("принята ложная метка в %q", token)
		}
	}
}

func TestQwenPromptAccentForms(t *testing.T) {
	for _, word := range []string{"вод+ы", "вод+Ы", "водЫ", "воды́", "водЫ́", "вод+Ы́"} {
		const want = "мЕньше водЫ!"
		if got := qwenPrompt("м+еньше " + word + "!"); got != want || qwenPrompt(got) != want {
			t.Errorf("%q: получено %q", word, got)
		}
	}
}

func TestQwenPromptFinalPeriod(t *testing.T) {
	for text, want := range map[string]string{
		"Гонд+Он.": "гондОн", "Гонд+он": "гондОн",
		"Постой. Это я.  ": "Постой. Это я", "«Да».": "«Да»",
		"Это 2.5.": "Это 2.5", "Что?": "Что?", "Да!": "Да!", "Да?!": "Да?!",
		"Ну...": "Ну...", "Ну…": "Ну…", "Да!..": "Да!..", "Что?..": "Что?..",
		"Привет, мир; пока: всё.": "Привет, мир; пока: всё", ".": ".",
	} {
		if got := qwenPrompt(text); got != want {
			t.Errorf("для %q Qwen получила %q, ожидалось %q", text, got, want)
		}
	}
}

func TestRUAccentDictionaries(t *testing.T) {
	dir := t.TempDir()
	for file, data := range map[string]string{
		"accents.json.gz":   `{"гондон":"гонд+он","замок":"з+амок","день":"д+ень","слово":"друг+ое"}`,
		"omographs.json.gz": `{"замок":["з+амок","зам+ок"]}`,
	} {
		f, err := os.Create(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		z := gzip.NewWriter(f)
		if _, err := z.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	v := &voskText{dictionary: map[string]pronunciation{"гондон": {1, "g o1 n d o0 n"}}, variants: make(map[string]map[string]pronunciation)}
	if err := v.loadAccentDictionaries(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	resolve := func(_ context.Context, _, word, _ string, options map[string]pronunciation) (string, error) {
		if word != "замок" || len(options) != 2 {
			t.Fatal(word, options)
		}
		return "зам+ок", nil
	}
	text := "Гондон. Г+ондон. Го́ндон. Замок, день, слово."
	got, err := v.markStress(context.Background(), text, resolve)
	if err != nil || got != "Гонд+он. Г+ондон. Г+ондон. Зам+ок, день, слово." {
		t.Fatal(got, err)
	}
}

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

func TestMatchWordPausesWithDifferentCounts(t *testing.T) {
	original := phrasing{span{0, 1900}, []span{{350, 600}, {1050, 1450}}}
	dub := phrasing{span{0, 1550}, []span{{350, 450}, {610, 710}, {1000, 1100}}}
	in, out := matchPhrases(original, dub, "Now take me to the door", "Теперь проводи меня до двери", 1000)
	if !slices.Equal(in, []span{{0, 350}, {450, 1000}, {1100, 1550}}) ||
		!slices.Equal(out, []span{{0, 350}, {600, 1050}, {1450, 1900}}) {
		t.Fatal(in, out)
	}
	// Два одинаково близких русских промежутка оставляем в исходном виде.
	original = phrasing{span{0, 1200}, []span{{500, 700}}}
	dub = phrasing{span{0, 1200}, []span{{470, 570}, {630, 730}}}
	in, _ = matchPhrases(original, dub, "Stay with me", "Побудь со мной", 1000)
	if len(in) != 1 {
		t.Fatal(in)
	}
}

func TestPlacePausesWithLimitedTime(t *testing.T) {
	const frames = 1450
	src := pcm16{channels: 1, rate: 1000, samples: make([]byte, 1360*2)}
	in := []span{{0, 320}, {440, 780}, {900, 1280}}
	out := []span{{0, 280}, {480, 720}, {1080, 1450}}
	for _, part := range in {
		for j := part.start; j < part.end; j++ {
			le.PutUint16(src.samples[2*j:], 1000)
		}
	}
	got, ok := placePauses(context.Background(), src, in, out, frames)
	if !ok || got.frames() != frames {
		t.Fatal("не удалось разместить короткую запись")
	}
	// Для пауз осталось 410 мс. Дополнительные 170 мс делятся как 80:240.
	for j := 0; j < frames; j++ {
		voice := j < 320 || (j >= 483 && j < 823) || j >= 1070
		if (le.Uint16(got.samples[2*j:]) != 0) != voice {
			t.Fatalf("неожиданная граница речи у отсчёта %d", j)
		}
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
