package dub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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
	got, err := adaptSubtitle(context.Background(), "(Строго.) Давайте, оставайтесь собранными.", adaptWording, 1.25, measure)
	if err != nil || got.text != "Соберитесь!" || len(*prompts) != 4 || !strings.Contains((*prompts)[0], "1.250") || !strings.Contains((*prompts)[2], "3.500") {
		t.Fatal(got, err, *prompts)
	}
}

func TestAdaptationPreservesMeaningAndAddress(t *testing.T) {
	fieldReplies(t, "line", `{"line":"Соберись."}`)
	measure := func(text string) (timedPhrase, error) {
		if text == "Давайте, соберитесь." {
			return timedPhrase{text: text, seconds: 2.5}, nil
		}
		return timedPhrase{text: text, seconds: 1}, nil
	}
	got, err := adaptSubtitle(context.Background(), "Давайте, соберитесь.", adaptWording, 1, measure)
	if err != nil || got.text != "Давайте, соберитесь." {
		t.Fatal(got, err)
	}
}

func TestAdaptationKeepsClosestMeasuredPhrase(t *testing.T) {
	prompts := fieldReplies(t, "line", `{"line":"Давай."}`, `{"line":"Давай скорее."}`, `{"line":"Давай скорее."}`)
	const subtitle = "Давай же."
	measure := func(text string) (timedPhrase, error) {
		return timedPhrase{text: text, seconds: map[string]float64{subtitle: 1.2, "Давай.": 0.6, "Давай скорее.": 1.7}[text]}, nil
	}
	got, err := adaptSubtitle(context.Background(), subtitle, adaptWording, 1, measure)
	if err != nil || got.text != subtitle || len(*prompts) != 3 {
		t.Fatal(got, err)
	}
	got, err = adaptSubtitle(context.Background(), subtitle, keepExact, 1, measure)
	if err != nil || got.text != subtitle {
		t.Fatal(got, err)
	}
}

func TestAdaptationRejectsUnreadableAnswers(t *testing.T) {
	fieldReplies(t, "line", `{"line":"(Смеётся.)"}`, `{}`, `{"line":"Нечитаемая реплика"}`)
	_, err := adaptSubtitle(context.Background(), "(Смеётся.) Привет.", adaptWording, 1, func(string) (timedPhrase, error) {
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
			t.Fatalf("служебное число передано на пробный синтез: %q", s)
		}
		return timedPhrase{text: s, seconds: 1.67}, nil
	}
	got, err := adaptSubtitle(context.Background(), "Звучит отлично.", adaptWording, 1.673, measure)
	if err != nil || got.text != "Звучит отлично." {
		t.Fatal(got, err)
	}
	if addsNumber("Уровень 1,301.", "Уровень 1.301.") || !addsNumber("Уровень 11.301.", "Уровень 1.301.") {
		t.Fatal("перепутаны числа исходного текста и длительность")
	}
}

func TestOfficialSubtitleFitsWithoutRewriting(t *testing.T) {
	fieldReplies(t, "line")
	const subtitle = "Супер! Ты прирождённый мастер!"
	for _, seconds := range []float64{0.6, 2} {
		calls := 0
		got, err := adaptSubtitle(context.Background(), subtitle, preferOfficial, 2, func(text string) (timedPhrase, error) {
			calls++
			return timedPhrase{text, seconds}, nil
		})
		if err != nil || calls != 1 || got.text != subtitle {
			t.Fatal(got, err, calls)
		}
	}
}

func TestOfficialSubtitleTooLongStillAdapts(t *testing.T) {
	fieldReplies(t, "line", `{"line":"Готов."}`, `{"verdict":"да"}`)
	got, err := adaptSubtitle(context.Background(), "Я готов.", preferOfficial, 1, func(text string) (timedPhrase, error) {
		seconds := 1.
		if text == "Я готов." {
			seconds = 1.2
		}
		return timedPhrase{text: text, seconds: seconds}, nil
	})
	if err != nil || got.text != "Готов." {
		t.Fatal(got, err)
	}
}

func TestVoiceProbeRequiresAudibleSignal(t *testing.T) {
	voice := make([]float32, voiceRate)
	voice[0] = 1
	if audibleProbe(voice) {
		t.Fatal("щелчок принят за речь")
	}
	for i := range voice[:voiceRate/100] {
		voice[i] = -0.02
	}
	if !audibleProbe(voice) {
		t.Fatal("не принят слышимый сигнал")
	}
}

func TestAdaptationStripsModelMarkupBeforeTiming(t *testing.T) {
	fieldReplies(t, "line", "{\"line\":\"Вижу `Сайлент Хилл`!\"}", `{"verdict":"да"}`)
	got, err := adaptSubtitle(context.Background(), "(Тихо.) Вижу Silent Hill!", preferOfficial, 1, func(s string) (timedPhrase, error) {
		if s != "Вижу Сайлент Хилл!" {
			t.Fatalf("служебное оформление попало на пробный синтез: %q", s)
		}
		return timedPhrase{text: s, seconds: 1}, nil
	})
	if err != nil || got.text != "Вижу Сайлент Хилл!" {
		t.Fatal(got, err)
	}
}

func TestInvalidAdaptationUsesSourceBeforeSynthesis(t *testing.T) {
	for _, tc := range []struct{ source, candidate string }{
		{"Ага.", "Ага,»,"},
		{"Ага, погнали по новой.", "Ага, поехали»,"},
		{"Ага, погнали по новой.", "Ага, поехали»."},
		{"Ага, погнали по новой.", "#Поехали!"},
		{"Что?", "Что?,"},
		{"Что?", "Что!!!"},
		{"Как скажешь.", "Скажешь."},
		{"Дай разберусь.", "Дай."},
		{"Не трогай эти часы.", "Трогай эти часы."},
		{"Конечно.", "Да.да"},
		{"Я т-так вспотел... аж промок.", "Я так вспотел, аж промок.промок"},
		{"В-все видели?! Я зажигал! Нет! Я топил. Водобой!", "В- все в+идели?! Я топ+ил. Водоб+ой!водоб+ой"},
		{"Мне нравится. В духе сегодняшнего дня.", "Мне нр+авится. В д+ухе дня.в д+ухе дня"},
	} {
		t.Run(tc.candidate, func(t *testing.T) {
			reply, err := json.Marshal(map[string]string{"line": tc.candidate})
			if err != nil {
				t.Fatal(err)
			}
			fieldReplies(t, "line", string(reply))
			got, err := adaptSubtitle(context.Background(), tc.source, preferOfficial, 1, func(text string) (timedPhrase, error) {
				if text != tc.source {
					t.Fatalf("повреждённая фраза попала на пробный синтез: %q", text)
				}
				return timedPhrase{text: text, seconds: 2}, nil
			})
			if err != nil || got.text != tc.source || got.seconds != 2 {
				t.Fatal(got, err)
			}
		})
	}
}

func TestRejectedMeaningRestoresOriginalAfterBetterCandidate(t *testing.T) {
	const source = "Останься у двери и жди меня."
	fieldReplies(t, "line", `{"line":"Жди меня у двери."}`, `{"verdict":"да"}`, `{"line":"Иди к двери."}`, `{"verdict":"нет"}`)
	got, err := adaptSubtitle(context.Background(), source, preferOfficial, 1, func(text string) (timedPhrase, error) {
		return timedPhrase{text: text, seconds: map[string]float64{source: 3, "Жди меня у двери.": 2, "Иди к двери.": 1}[text]}, nil
	})
	if err != nil || got.text != source {
		t.Fatal(got, err)
	}
}

func TestDubEchoComparedWithSubtitle(t *testing.T) {
	for _, tc := range []struct {
		subtitle, prepared string
		echo               bool
	}{
		{"Ещё.", "Ещ+ё! ещЕ́.", true},
		{"В духе дня.", "В д+ухе дня. В духе дня!", true},
		{"(Да, да.) Конечно.", "Да.да", true},
		{"Ещё, ещё!", "Ещ+ё! ещЕ́.", false},
		{"Ещё, ещё!", "Ещё! Ещё! Ещё!", true},
		{"Конечно, конечно...", "Да, да.", false},
		{"Я т-так вспотел... аж промок.", "Я т-так вспот+ел... аж пром+ок.", false},
		{"Мне нравится. В духе сегодняшнего дня.", "Мне нравится. В духе дня.", false},
		{"", "Да.да", false},
	} {
		if got := addedDubEcho(tc.subtitle, tc.prepared); got != tc.echo {
			t.Errorf("субтитр %q, текст %q: повтор = %v", tc.subtitle, tc.prepared, got)
		}
	}
}

func TestLegacyDubEchoRestoredForFolder(t *testing.T) {
	p, item, _ := reviewFixture(t)
	line := item.line
	const source, bad = "Я т-так вспотел... аж промок.", "Я так вспотел, аж промок.промок"
	txt := p.file(p.Paths.DubText, line.ID+".txt")
	for path, content := range map[string]string{
		p.file(p.Paths.TranslateText, line.ID+".txt"): source,
		txt: bad,
	} {
		if err := atomicWrite(path, []byte(content+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	old := lineState{AccentText: accentSignature(bad)}
	p.Progress.Lines[line.ID] = old
	if state := p.inspectLine(line, old); state.Adapted || state.State != "pending_adaptation" {
		t.Fatal(state)
	}
	ctx := withEngine(context.Background(), omniVoice)
	if _, err := p.synthesizeTake(ctx, line, options{text: bad}, t.TempDir()); !errors.Is(err, errUnusableTake) {
		t.Fatalf("проба с повтором: %v", err)
	}
	if err := p.commitReview(reviewTake{ID: line.ID, Text: source, Spoken: bad}); !errors.Is(err, errUnusableTake) {
		t.Fatalf("приём старой пробы с повтором: %v", err)
	}
	if _, err := os.Stat(p.file(reviewDir, "accepting.json")); !os.IsNotExist(err) {
		t.Fatal("произошла запись отклонённой пробы", err)
	}
	tone := recorder{initialized: true, frontend: &accentLexicon{}}
	next, _, err := p.prepareFolderTake(ctx, line, &tone, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readTextFile(txt)
	if err != nil || withoutStress(got) != source || !p.inspectLine(line, next).Adapted {
		t.Fatalf("после восстановления: %q, %v", got, err)
	}
}

func TestRejectedAdaptationOmitsStageDirectionFromFallback(t *testing.T) {
	fieldReplies(t, "line", `{"line":"Помоги»,."}`)
	got, err := adaptSubtitle(context.Background(), "(Шёпотом.) Помоги мне.", preferOfficial, 1, func(text string) (timedPhrase, error) {
		if text != "Помоги мне." {
			t.Fatalf("в пробу попал неверный текст: %q", text)
		}
		return timedPhrase{text: text, seconds: 1.5}, nil
	})
	if err != nil || got.text != "Помоги мне." {
		t.Fatal(got, err)
	}
}

func TestOrdinarySpeechPunctuationAllowed(t *testing.T) {
	for _, text := range []string{"Серьёзно?!", "Он сказал: «Давай, идём!»", "Ну... может быть.", "Он сказал: «Это „Привет“!»"} {
		if problem := adaptationProblem("Он что-то сказал.", text); problem != "" {
			t.Errorf("%q: %s", text, problem)
		}
	}
}

func TestBuildPreparesSubtitleWithoutSynthesizingPreview(t *testing.T) {
	for _, engine := range []ttsEngine{cosyVoice, qwenTTS} {
		t.Run(engine.String(), func(t *testing.T) {
			p, item, _ := reviewFixture(t)
			line := item.line
			p.Pronunciations = map[string]string{"Fuego": "Фуэго"}
			if err := atomicWrite(p.file(p.Paths.TranslateText, line.ID+".txt"), []byte("(тихо) Fuego, воды!")); err != nil {
				t.Fatal(err)
			}
			prompts := fieldReplies(t, "line")
			t.Setenv("PATH", t.TempDir())
			r := recorder{initialized: true, frontend: &accentLexicon{accents: map[string]uint8{"воды": uint8(len("вод"))}}}
			state, err := p.adaptLine(withEngine(context.Background(), engine), line, &r, true)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(p.file(p.Paths.DubText, line.ID+".txt"))
			if err != nil || string(data) != "Фуэго, вод+ы!\n" || !state.Adapted || len(*prompts) != 0 {
				t.Fatal(string(data), state, *prompts, err)
			}
		})
	}
}
