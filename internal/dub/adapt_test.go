package dub

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdaptSubtitleMeasuresCandidates(t *testing.T) {
	prompts := fieldReplies(t, "line", `{"line":"Давайте, оставайтесь собранными."}`, `{"verdict":"да"}`, `{"line":"Соберитесь!"}`, `{"verdict":"да"}`)
	durations := map[string]float64{"Давайте, оставайтесь собранными.": 3.5, "Соберитесь!": 1.24}
	measure := func(text string) (timedPhrase, error) {
		seconds, ok := durations[text]
		if !ok {
			t.Fatalf("посторонний текст в синтезе: %q", text)
		}
		return timedPhrase{text: text, seconds: seconds}, nil
	}
	got, err := adaptSubtitle(context.Background(), "(Строго.) Давайте, оставайтесь собранными.", false, 1.25, measure)
	if err != nil || got.text != "Соберитесь!" || len(*prompts) != 4 || !strings.Contains((*prompts)[0], "1.250") || !strings.Contains((*prompts)[2], "3.500") {
		t.Fatal(got, err, *prompts)
	}
}

func TestAdaptationPreservesMeaningAndAddress(t *testing.T) {
	fieldReplies(t, "line", `{"line":"Соберись."}`, `{"line":"Уходите."}`, `{"verdict":"нет"}`, `{"line":"Соберитесь."}`, `{"verdict":"да"}`)
	measure := func(text string) (timedPhrase, error) {
		if text == "Давайте, соберитесь." {
			return timedPhrase{text: text, seconds: 2.5}, nil
		}
		return timedPhrase{text: text, seconds: 1}, nil
	}
	got, err := adaptSubtitle(context.Background(), "Давайте, соберитесь.", false, 1, measure)
	if err != nil || got.text != "Соберитесь." {
		t.Fatal(got, err)
	}
}

func TestAdaptationKeepsClosestMeasuredPhrase(t *testing.T) {
	prompts := fieldReplies(t, "line", `{"line":"Давай."}`, `{"line":"Давай скорее."}`, `{"line":"Давай скорее."}`)
	const subtitle = "Давай же."
	measure := func(text string) (timedPhrase, error) {
		return timedPhrase{text: text, seconds: map[string]float64{subtitle: 1.2, "Давай.": 0.6, "Давай скорее.": 1.7}[text]}, nil
	}
	got, err := adaptSubtitle(context.Background(), subtitle, false, 1, measure)
	if err != nil || got.text != subtitle || len(*prompts) != 3 {
		t.Fatal(got, err)
	}
	got, err = adaptSubtitle(context.Background(), subtitle, true, 1, measure)
	if err != nil || got.text != subtitle {
		t.Fatal(got, err)
	}
}

func TestAdaptationRejectsUnreadableAnswers(t *testing.T) {
	fieldReplies(t, "line", `{"line":"(Смеётся.)"}`, `{}`, `{"line":"Нечитаемая реплика"}`)
	_, err := adaptSubtitle(context.Background(), "(Смеётся.) Привет.", false, 1, func(string) (timedPhrase, error) {
		return timedPhrase{}, errPronunciation
	})
	if err == nil || errors.Is(err, errPronunciation) {
		t.Fatal(err)
	}
}

func TestAdaptationTracksSubtitleAndOriginal(t *testing.T) {
	root := t.TempDir()
	put := func(path, text string) {
		t.Helper()
		if err := atomicWrite(filepath.Join(root, path), []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	put("spec.yaml", exampleSpec+"paths: {translate_text_for_dub: for-dub}\n")
	put("original/s/one.wav", "исходный звук")
	put("translate_text/s/one.txt", "Исходный субтитр.")
	p, err := readProfile(root, "adapt")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		p.inspect(context.Background())
		state := p.Progress.Lines["s/one"]
		if state.Adapted != want || (p.Progress.Adapted == 1) != want || !state.Translated {
			t.Fatal(state)
		}
	}
	check(false)
	put("for-dub/s/one.txt", "Текст для дубляжа.")
	check(true)
	put("for-dub/s/one.txt", "Ручная правка.")
	check(true)
	put("original/s/one.wav", "другая запись")
	check(false)
	check(false)
	put("original/s/one.wav", "исходный звук")
	check(true)
	put("translate_text/s/one.txt", "Субтитр изменён.")
	check(false)
}

func TestTimingNumberIsRejectedBeforeSpeech(t *testing.T) {
	fieldReplies(t, "line", `{"line":"Звучит отлично. 1.301 с."}`, `{"line":"Звучит отлично."}`)
	measure := func(s string) (timedPhrase, error) {
		if s != "Звучит отлично." {
			t.Fatalf("служебное число передано в Vosk: %q", s)
		}
		return timedPhrase{text: s, seconds: 1.67}, nil
	}
	got, err := adaptSubtitle(context.Background(), "Звучит отлично.", false, 1.673, measure)
	if err != nil || got.text != "Звучит отлично." {
		t.Fatal(got, err)
	}
	if addsNumber("Уровень 1,301.", "Уровень 1.301.") || !addsNumber("Уровень 11.301.", "Уровень 1.301.") {
		t.Fatal("перепутаны числа исходного текста и длительность")
	}
}
