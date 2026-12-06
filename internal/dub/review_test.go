package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewQueueUsesMaximumAndReadyState(t *testing.T) {
	p := &profile{spec: spec{Progress: progress{Lines: map[string]lineState{}}}}
	for _, row := range []struct {
		id       string
		speed    float64
		state    string
		reviewed bool
	}{
		{"обычная", 1, "ready", false}, {"ниже", 1.499, "ready", false}, {"граница", 1.5, "ready", false},
		{"сильнее", 2.4, "ready", false}, {"проверена", 3, "ready", true}, {"удалена", 3, "pending_dub", false},
	} {
		p.Lines = append(p.Lines, lineSpec{ID: row.id})
		p.Progress.Lines[row.id] = lineState{MaxSpeed: row.speed, Reviewed: row.reviewed, State: row.state}
	}
	rows, err := p.reviewItems(context.Background())
	if err != nil || len(rows) != 2 || rows[0].line.ID != "сильнее" || rows[1].line.ID != "граница" {
		t.Fatal(rows, err)
	}
}

func TestHistoricalSpeedMatchesWAVAndProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "дубль.wav")
	if err := os.WriteFile(path, []byte("WAV"), 0600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Millisecond)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	record := func(delta time.Duration, pid int, msg string) string {
		return fmt.Sprintf("time=%s level=INFO msg=%q pid=%d\n", at.Add(delta).Format(time.RFC3339Nano), msg, pid)
	}
	saved := "Озвучено «Да». Сохранено 12 отсчётов в " + path + "."
	raw := record(-time.Second, 42, "Оригинал  1.000 с") + record(-time.Second, 43, "Оригинал  0.900 с") +
		record(-time.Millisecond, 42, "Using time ratio 0.4 and frequency ratio 1") + record(-time.Millisecond, 43, "Using time ratio 0.01 and frequency ratio 1") +
		record(0, 42, "Using time ratio 0.8 and frequency ratio 1") + record(time.Millisecond, 42, saved)
	log := filepath.Join(dir, "проверка.log")
	if err := os.WriteFile(log, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	pending := map[string]string{path: "one"}
	out := map[string]float64{}
	if err := readRenderLog(context.Background(), log, pending, out); err != nil || out["one"] != 2.5 {
		t.Fatal(out, err)
	}
	out = map[string]float64{}
	if err := os.Chtimes(path, at.Add(time.Minute), at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := readRenderLog(context.Background(), log, pending, out); err != nil || len(out) != 0 {
		t.Fatal(out, err)
	}
}

func reviewFixture(t *testing.T) (*profile, reviewItem, reviewTake) {
	t.Helper()
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := atomicWrite(filepath.Join(root, path), []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	const id = "s/one"
	write("spec.yaml", exampleSpec)
	write("original/s/one.wav", "оригинал")
	v := make([]float32, 256)
	v[0] = 1
	fp, _ := json.Marshal(voicePrint{encoderSHA, textDigest([]byte("оригинал")), v})
	write("characters/hero.json", string(fp))
	for _, path := range []string{"translate_text", "translate_text_for_dub", "translate"} {
		write(path+"/"+id+".txt", "Текущий.\n")
	}
	write("translate/"+id+".wav", "готовый")
	p, err := readProfile(root, "build")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := p.Progress.Lines[id]
	s.State, s.Audio, s.Words, s.MaxSpeed = "ready", textDigest([]byte("готовый")), textDigest([]byte("Текущий.\n")), 2
	p.Progress.Lines[id] = s
	p.summarize()
	p.Progress.Archive = "ready"
	if err = p.save(); err != nil {
		t.Fatal(err)
	}
	c := reviewTake{ID: id, BaseInput: s.Input, BaseAudio: s.Audio, BaseWords: s.Words, BaseText: "Текущий.", Text: "Зам+ок!", Spoken: "Зам+ок!", Audio: textDigest([]byte("новый")), Speed: 1.75}
	if err = atomicWrite(p.reviewPath(id, c.Audio+".wav"), []byte("новый")); err != nil {
		t.Fatal(err)
	}
	if err = writeTake(p.reviewPath(id, "candidate.json"), c); err != nil {
		t.Fatal(err)
	}
	return p, reviewItem{p.Lines[0], s.Input, s.Audio, 2}, c
}

func TestReviewAcceptAndRecover(t *testing.T) {
	for _, mode := range []string{"оставить", "принять", "после первого файла", "чужая правка"} {
		t.Run(mode, func(t *testing.T) {
			p, item, c := reviewFixture(t)
			wav := p.file(p.Paths.Translate, c.ID+".wav")
			before, _ := fileDigest(wav)
			if before != item.audio {
				t.Fatal("проба заменила основной WAV")
			}
			var err error
			switch mode {
			case "оставить":
				err = acceptReview(p.root, item, "")
			case "принять":
				if err := acceptReview(p.root, item, "устаревшая проба"); err == nil {
					t.Fatal("принята другая проба")
				}
				err = acceptReview(p.root, item, signature(c))
			default:
				if err = writeTake(p.file(reviewDir, "accepting.json"), c); err != nil {
					t.Fatal(err)
				}
				text := c.Text
				if mode == "чужая правка" {
					text = "Другой перевод"
				}
				if err = atomicWrite(p.file(p.Paths.DubText, c.ID+".txt"), []byte(text+"\n")); err != nil {
					t.Fatal(err)
				}
				var f *os.File
				_, f, err = lockProfile(p.root, "status")
				if f != nil {
					f.Close()
				}
				if mode == "чужая правка" {
					got, _ := fileDigest(wav)
					if err == nil || got != before {
						t.Fatal(got, err)
					}
					return
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			p, err = readProfile(p.root, "status")
			if err != nil {
				t.Fatal(err)
			}
			archive := p.Progress.Archive
			if err = p.inspect(context.Background()); err != nil {
				t.Fatal(err)
			}
			s := p.Progress.Lines[c.ID]
			if s.State != "ready" || !s.Reviewed {
				t.Fatal(s)
			}
			if mode == "оставить" {
				if s.Audio != before || archive != "ready" {
					t.Fatal(s, archive)
				}
			} else if s.Audio != c.Audio || s.MaxSpeed != c.Speed || archive != "pending" {
				t.Fatal(s, archive)
			}
			if rows, err := p.reviewItems(context.Background()); err != nil || len(rows) != 0 {
				t.Fatal(rows, err)
			}
			if err := atomicWrite(wav, []byte(strings.Repeat("x", 100))); err != nil {
				t.Fatal(err)
			}
			s = p.inspectLine(item.line, s)
			if s.Reviewed || s.MaxSpeed != 0 || s.State == "ready" {
				t.Fatal(s)
			}
		})
	}
}
