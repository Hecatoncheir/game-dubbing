package dub

import (
	"archive/zip"
	"context"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestShortTakeChecksMeaningThenMeasuresTheActualVoice(t *testing.T) {
	prompts := fieldReplies(t, "line",
		`{"line":"Готово!"}`, `{"verdict":"нет"}`,
		`{"line":"Я берусь!"}`, `{"verdict":"да"}`,
		`{"line":"Сделаю!"}`, `{"verdict":"да"}`)
	var recorded []string
	d, err := selectShortTake(context.Background(), "I'm on it!", "Будет сделано!", "Б+удет сд+елано!", false, &timingOverflow{2, 1}, func(text string) (string, error) {
		recorded = append(recorded, text)
		if text == "Я берусь!" {
			return "", &timingOverflow{1.24, 1}
		}
		return "Сд+елаю!", nil
	})
	if err != nil || d.revised != "Сд+елаю!" || d.review != "" || !slices.Equal(recorded, []string{"Я берусь!", "Сделаю!"}) {
		t.Fatal(d, recorded, err)
	}
	for _, needle := range []string{"I'm on it!", "Будет сделано!", "1.240"} {
		if !strings.Contains((*prompts)[4], needle) {
			t.Fatal("в запросе нет исходных данных или замера", needle, (*prompts)[4])
		}
	}
}

func TestTimingFallbackKeepsFirstTextAndRequiresReview(t *testing.T) {
	fieldReplies(t, "line", `{"line":"Мы начнём."}`, `{"line":"Можем уйти."}`, `{"verdict":"нет"}`, `{"line":"Можем начинать."}`, `{"verdict":"да"}`)
	d, err := selectShortTake(context.Background(), "We can start.", "Мы можем начать.", "Мы можем начать.", false, &timingOverflow{2, 1}, func(string) (string, error) {
		return "", &timingOverflow{1.4, 1}
	})
	if err != nil || d.revised != "" || !strings.Contains(d.review, "1.400") {
		t.Fatal(d, err)
	}
	d, err = selectShortTake(context.Background(), "", "Без изменений.", "Без изменений.", true, &timingOverflow{1.05, 1}, nil)
	if err != nil || !strings.Contains(d.review, "дословная") {
		t.Fatal(d, err)
	}
}

func TestNaturalFitKeepsQuietVoicesAndOnlyTrimsEdges(t *testing.T) {
	const rate = 1000
	src := pcm16{2, rate, make([]byte, 4*rate)}
	for i := 100; i < 800; i++ {
		// Включаем тихое начало и окончание, не отмеченные детектором фраз.
		le.PutUint16(src.samples[4*i:], 150)
	}
	ref := wavInfo{Rate: rate, Frames: 720}
	dub := phrasing{speech: span{150, 700}}
	o := options{naturalOnly: true, output: filepath.Join(t.TempDir(), "result.wav")}
	if err := fitNatural(context.Background(), src, phrasing{speech: span{0, 720}}, dub, ref, o, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	p, err := readWave(o.output)
	if err != nil {
		t.Fatal(err)
	}
	if p.frames() != 720 || p.channels != 2 {
		t.Fatal(p.frames(), p.channels)
	}
	voiced := 0
	for i := range p.frames() {
		if le.Uint16(p.samples[4*i:]) == 150 {
			voiced++
		}
		if le.Uint16(p.samples[4*i+2:]) != 0 {
			t.Fatal("нарушен баланс каналов")
		}
	}
	if voiced != 700 {
		t.Fatal("потерян тихий участок", voiced)
	}
	ref.Frames = 650
	err = fitNatural(context.Background(), src, phrasing{speech: span{0, 650}}, dub, ref, o, t.TempDir())
	var over *timingOverflow
	if !errors.As(err, &over) || over.needed != .7 {
		t.Fatal(over, err)
	}
}

func TestSubtitleWordsForFirstTake(t *testing.T) {
	got, err := subtitleWords("(Вздыхает.) Я могу продолжить.")
	if err != nil || got != "Я могу продолжить." {
		t.Fatal(got, err)
	}
	if _, err := subtitleWords("(Шаги.)"); err == nil {
		t.Fatal("у ремарки нет произносимого текста")
	}
}

func TestShorteningDoesNotDiscardBreathingInsideAPause(t *testing.T) {
	src := pcm16{1, 1000, make([]byte, 2000)}
	le.PutUint16(src.samples[2*500:], 100)
	in, out := protectQuietAudio(src, []span{{0, 300}, {700, 1000}}, []span{{0, 300}, {400, 700}})
	if !slices.Equal(in, []span{{0, 1000}}) || !slices.Equal(out, []span{{0, 700}}) {
		t.Fatal(in, out)
	}
}

func TestShorteningKeepsExplicitAbilityFromOriginal(t *testing.T) {
	if !losesModality("I can keep going.", "Я продолжу.", "Продолжу.") ||
		losesModality("I can keep going.", "Я могу продолжить.", "Смогу продолжить.") ||
		losesModality("I'm on it!", "Будет сделано!", "Сделаю!") {
		t.Fatal("неверная проверка возможности действия")
	}
}

func TestTimingReviewSurvivesScanBelowOldSpeedThreshold(t *testing.T) {
	p, item, _ := reviewFixture(t)
	s := p.Progress.Lines[item.line.ID]
	s.MaxSpeed, s.TimingReview = 1.08, "доступно 1.000 с, нужно 1.080 с"
	p.Progress.Lines[item.line.ID] = s
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	q, err := readProfile(p.root, "status")
	if err != nil {
		t.Fatal(err)
	}
	if err = q.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := q.reviewItems(context.Background())
	if err != nil || len(rows) != 1 || rows[0].timing != s.TimingReview {
		t.Fatal(rows, err)
	}
	if err := q.processStages(context.Background(), "pack", ""); err != nil {
		t.Fatal(err)
	}
	packed, err := zip.OpenReader(q.file(q.Paths.Dist, q.Package.Archive))
	if err != nil {
		t.Fatal(err)
	}
	defer packed.Close()
	if len(packed.File) != 1 || packed.File[0].Name != "Audio/one.wav" {
		t.Fatal("в архиве нет дубля из очереди прослушивания")
	}
}

func TestRenderTimedTakeCompletesWithoutOllama(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "rubberband"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("для проверки нужен %s", tool)
		}
	}
	for _, tc := range []struct {
		name        string
		voice, tail int
		wantRetry   bool
	}{
		{"короче оригинала", 4800, 0, false},
		{"мешает только тишина короче порога детектора", 7840, 400, false},
		{"речь помещается с запасом в один отсчёт", 7999, 400, false},
		{"дольше оригинала", 8800, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			prev := ollama
			t.Cleanup(func() { ollama = prev })
			ollama = &http.Client{Transport: chatTransport(func(*http.Request) (*http.Response, error) {
				requests++
				return nil, errors.New("тест без локального сервера")
			})}
			dir := t.TempDir()
			p := &profile{root: dir}
			speed := 1.0
			o := options{timing: &takeTiming{}, maxSpeed: &speed, noIntonation: true, text: "Готово.", reference: filepath.Join(dir, "original.wav"), previous: filepath.Join(dir, "dub.wav"), output: filepath.Join(dir, "result.wav")}
			wave := func(path string, voiced, tail int) {
				audio := pcm16{1, 8000, make([]byte, 2*(voiced+tail))}
				for i := range voiced {
					le.PutUint16(audio.samples[i*2:], uint16(2000+i%71))
				}
				if err := writePCM(path, audio); err != nil {
					t.Fatal(err)
				}
			}
			wave(o.reference, 8000, 0)
			wave(o.previous, tc.voice, tc.tail)
			if err := p.renderTimedTake(context.Background(), lineSpec{ID: "test"}, o.text, o, dir); err != nil {
				t.Fatal(err)
			}
			track, err := readWave(o.output)
			if err != nil {
				t.Fatal(err)
			}
			if track.frames() != 8000 || o.timing.frames != 8000 || o.timing.revised != "" || (requests != 0) != tc.wantRetry || (o.timing.review != "") != tc.wantRetry || (speed > 1) != tc.wantRetry {
				t.Fatal(track.frames(), o.timing, requests, speed)
			}
		})
	}
}

func TestShortTakeRetriesCorrectedPunctuation(t *testing.T) {
	fieldReplies(t, "line", "{\"line\":\"Иду.`\"}", `{"line":"Иду!"}`, `{"verdict":"да"}`)
	result, err := selectShortTake(context.Background(), "On my way.", "Уже направляюсь.", "Уже направляюсь.", false, &timingOverflow{2, 1}, func(text string) (string, error) {
		if text != "Иду!" {
			t.Fatalf("неожиданная формулировка для синтеза: %q", text)
		}
		return text, nil
	})
	if err != nil || result.revised != "Иду!" {
		t.Fatal(result, err)
	}
}
