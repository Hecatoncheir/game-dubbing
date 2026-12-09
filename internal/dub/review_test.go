package dub

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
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
	original := testPCM(2, 1, -2, 300, -400)
	write("original/s/one.wav", string(original))
	v := make([]float32, 256)
	v[0] = 1
	fp, _ := json.Marshal(voicePrint{encoderSHA, textDigest(original), v})
	write("characters/hero.json", string(fp))
	for _, path := range []string{"translate_text", "translate_text_for_dub", "translate"} {
		write(path+"/"+id+".txt", "Текущий.\n")
	}
	dub := testPCM(1, 17, 24)
	write("translate/"+id+".wav", string(dub))
	p, err := readProfile(root, "build")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := p.Progress.Lines[id]
	s.State, s.Audio, s.Words, s.MaxSpeed = "ready", textDigest(dub), textDigest([]byte("Текущий.\n")), 2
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
	return p, reviewItem{line: p.Lines[0], input: s.Input, audio: s.Audio, speed: 2}, c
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

func TestReviewUseOriginal(t *testing.T) {
	ctx := context.Background()
	p, item, _ := reviewFixture(t)
	id := item.line.ID
	if err := os.RemoveAll(p.reviewPath(id, "")); err != nil {
		t.Fatal(err)
	}
	m := &dashboard{ctx: ctx, page: reviewPage, review: &reviewMenu{p: p, rows: []reviewItem{item}}}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("O")})
	if cmd == nil || m.live == nil || m.live.operation != acceptStage {
		t.Fatal("клавиша O не запустила замену WAV")
	}
	result := cmd().(tea.BatchMsg)[1]().(jobResult)
	m.Update(result)
	if result.err != nil || len(m.review.rows) != 0 {
		t.Fatal("реплика осталась в очереди", result.err)
	}
	p, err := readProfile(p.root, "build")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.inspect(ctx); err != nil {
		t.Fatal(err)
	}
	s := p.Progress.Lines[id]
	if !s.UseOriginal || !s.Reviewed || s.State != "ready" || s.Words != "" || s.MaxSpeed != 1 || p.Progress.Archive != "pending" {
		t.Fatal(s, p.Progress.Archive)
	}
	original, err := os.ReadFile(p.file(p.Paths.Original, id+".wav"))
	if err != nil {
		t.Fatal(err)
	}
	wav := p.file(p.Paths.Translate, id+".wav")
	if got, err := os.ReadFile(wav); err != nil || !bytes.Equal(original, got) {
		t.Fatal("в translate должна быть точная копия оригинала", err)
	}
	for _, dir := range []string{p.Paths.TranslateText, p.Paths.DubText} {
		if got, err := os.ReadFile(p.file(dir, id+".txt")); err != nil || string(got) != "Текущий.\n" {
			t.Fatal("изменился текст", dir, err)
		}
	}
	if err := p.processStages(ctx, "build", ""); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(p.file(p.Paths.Dist, p.Package.Archive))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if got, err := fs.ReadFile(&z.Reader, "Audio/one.wav"); err != nil || !bytes.Equal(original, got) {
		t.Fatal("неверная запись в ZIP", err)
	}
	if err := os.Remove(wav); err != nil {
		t.Fatal(err)
	}
	if s := p.inspectLine(item.line, s); s.State != "pending_dub" || s.UseOriginal || s.Reviewed {
		t.Fatal("после удаления копии нужна новая озвучка", s)
	}
}

func TestOriginalCopyRecovery(t *testing.T) {
	p, item, c := reviewFixture(t)
	id := item.line.ID
	src := p.file(p.Paths.Original, id+".wav")
	original, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	wav := p.file(p.Paths.Translate, id+".wav")
	intent := p.file(reviewDir, "accepting.json")
	take := reviewTake{ID: id, BaseInput: item.input, BaseAudio: item.audio, BaseWords: c.BaseWords, Audio: textDigest(original), UseOriginal: true}
	if err := writeTake(intent, take); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if err := p.resumeReview(); err == nil {
		t.Fatal("подтверждено копирование отсутствующего оригинала")
	}
	if got, err := fileDigest(wav); err != nil || got != item.audio {
		t.Fatal("прежний WAV потерян", err)
	}
	if err := atomicWrite(src, original); err != nil {
		t.Fatal(err)
	}
	// Остановка между заменой WAV и сохранением прогресса.
	if err := atomicWrite(wav, original); err != nil {
		t.Fatal(err)
	}
	reopened, lock, err := lockProfile(p.root, "status")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if s := reopened.Progress.Lines[id]; !s.UseOriginal || s.Audio != take.Audio || !s.Reviewed {
		t.Fatal(s)
	}
	if _, err := os.Stat(intent); !os.IsNotExist(err) {
		t.Fatal("замена осталась незавершённой", err)
	}
}
