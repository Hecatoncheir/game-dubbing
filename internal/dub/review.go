package dub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const reviewSpeed = 1.5
const reviewDir = ".dub-review"

type reviewItem struct {
	line         lineSpec
	input, audio string
	speed        float64
}

func (p *profile) reviewItems(ctx context.Context) ([]reviewItem, error) {
	old, err := p.loggedSpeeds(ctx)
	if err != nil {
		return nil, err
	}
	var rows []reviewItem
	for _, l := range p.Lines {
		s := p.Progress.Lines[l.ID]
		speed := s.MaxSpeed
		if speed == 0 {
			speed = old[l.ID]
		}
		if s.State == "ready" && !s.Reviewed && speed >= reviewSpeed {
			rows = append(rows, reviewItem{l, s.Input, s.Audio, speed})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].speed > rows[j].speed })
	return rows, nil
}

func printReview(ctx context.Context, root string) error {
	p, err := readProfile(root, "status")
	if err != nil {
		return err
	}
	if err = p.inspect(ctx); err != nil {
		return err
	}
	rows, err := p.reviewItems(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%s · Требуют прослушивания: %d (от %.1f×)\n", p.Game, len(rows), reviewSpeed)
	for _, row := range rows {
		fmt.Printf("  %.2f×  %s · %s\n", row.speed, row.line.Character, row.line.ID)
	}
	return nil
}

func lockProfile(root, stage string) (*profile, *os.File, error) {
	f, err := os.Open(root)
	if err != nil {
		return nil, nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("профиль занят: %w", err)
	}
	p, err := readProfile(root, stage)
	if err == nil {
		err = p.resumeReview()
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return p, f, nil
}

type reviewTake struct {
	ID, BaseInput, BaseAudio, BaseWords, BaseText string
	Text, Spoken, Audio                           string
	Speed                                         float64
}

func (p *profile) reviewPath(id, name string) string {
	return p.file(reviewDir, filepath.Join(signature(id), name))
}

func (p *profile) candidate(item reviewItem) (*reviewTake, error) {
	var t reviewTake
	raw, err := os.ReadFile(p.reviewPath(item.line.ID, "candidate.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if t.ID != item.line.ID || t.BaseInput != item.input || t.BaseAudio != item.audio {
		return nil, nil
	}
	if !validTake(t) {
		return nil, errors.New("повреждены данные пробного дубля")
	}
	return &t, nil
}

func textDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func validTake(t reviewTake) bool {
	return localPath(t.ID) && len(t.Audio) == 64 && strings.Trim(t.Audio, "0123456789abcdef") == "" && t.Text != "" && t.Spoken != "" && t.Speed >= 1
}

func (p *profile) reviewState(item reviewItem) (lineState, error) {
	p.inspectVoices()
	for _, l := range p.Lines {
		if l == item.line {
			s := p.inspectLine(l, p.Progress.Lines[l.ID])
			if s.State == "ready" && !s.Reviewed && s.Input == item.input && s.Audio == item.audio {
				return s, nil
			}
			break
		}
	}
	return lineState{}, errors.New("реплика изменилась. Откройте список заново")
}

func prepareReview(ctx context.Context, root string, item reviewItem, text string) error {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, "\r\n") {
		return errors.New("введите одну непустую реплику")
	}
	p, lock, err := lockProfile(root, "render")
	if err != nil {
		return err
	}
	defer lock.Close()
	s, err := p.reviewState(item)
	if err != nil {
		return err
	}
	id := item.line.ID
	before, err := readTextFile(p.file(p.Paths.DubText, id+".txt"))
	if err != nil {
		return err
	}
	dir := p.reviewPath(id, "")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".take-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	wav := filepath.Join(tmp, "take.wav")
	t := reviewTake{ID: id, BaseInput: s.Input, BaseAudio: s.Audio, BaseWords: s.Words, BaseText: before, Text: text}
	err = withRAM(ctx, func(ctx context.Context) error {
		return resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
			r := recorder{}
			defer r.close()
			var err error
			t.Spoken, t.Speed, err = p.recordTake(ctx, item.line, text, wav, &r)
			return err
		})
	})
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	t.Audio, err = fileDigest(wav)
	if err != nil {
		return err
	}
	if err = os.Rename(wav, p.reviewPath(id, t.Audio+".wav")); err != nil {
		return err
	}
	old, err := p.candidate(item)
	if err != nil {
		return err
	}
	if err = writeTake(p.reviewPath(id, "candidate.json"), t); err != nil {
		return err
	}
	if old != nil && old.Audio != t.Audio {
		os.Remove(p.reviewPath(id, old.Audio+".wav"))
	}
	return nil
}

func writeTake(path string, t reviewTake) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return atomicWrite(path, raw)
}

func acceptReview(root string, item reviewItem, candidateKey string) error {
	p, lock, err := lockProfile(root, "render")
	if err != nil {
		return err
	}
	defer lock.Close()
	s, err := p.reviewState(item)
	if err != nil {
		return err
	}
	id := item.line.ID
	if candidateKey == "" {
		s.MaxSpeed, s.Reviewed = item.speed, true
		p.Progress.Lines[id] = s
		if err = p.save(); err == nil {
			os.RemoveAll(p.reviewPath(id, ""))
		}
		return err
	}
	t, err := p.candidate(item)
	if err != nil {
		return err
	}
	if t == nil || t.BaseWords != s.Words || signature(t) != candidateKey {
		return errors.New("пробный дубль изменился. Прослушайте его ещё раз")
	}
	if hash, err := fileDigest(p.reviewPath(id, t.Audio+".wav")); err != nil || hash != t.Audio {
		return errors.New("не удалось подтвердить WAV пробного дубля")
	}
	if err = writeTake(p.file(reviewDir, "accepting.json"), *t); err != nil {
		return err
	}
	return p.resumeReview()
}

// После прерывания завершаем только уже подтверждённую замену. До принятия
// готовые WAV, текст и сведения для упаковки остаются в прежнем состоянии.
func (p *profile) resumeReview() error {
	intent := p.file(reviewDir, "accepting.json")
	raw, err := os.ReadFile(intent)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var t reviewTake
	if err = json.Unmarshal(raw, &t); err != nil {
		return err
	}
	if !validTake(t) {
		return errors.New("повреждены данные принятого дубля")
	}
	if p.references == nil {
		if err = p.loadSubtitles(); err != nil {
			return err
		}
	}
	for _, l := range p.Lines {
		if l.ID == t.ID {
			if err = p.applyTake(l, t); err != nil {
				return err
			}
			if err = os.Remove(intent); err != nil {
				return err
			}
			os.RemoveAll(p.reviewPath(t.ID, ""))
			return nil
		}
	}
	return fmt.Errorf("принятая реплика %s отсутствует в профиле", t.ID)
}

func (p *profile) applyTake(l lineSpec, t reviewTake) error {
	p.inspectVoices()
	old := p.Progress.Lines[l.ID]
	if old.Audio == t.Audio && old.Reviewed && p.inspectLine(l, old).State == "ready" {
		return nil
	}
	if old.Input != t.BaseInput || old.Audio != t.BaseAudio || old.Words != t.BaseWords {
		return errors.New("готовый дубль изменился до сохранения правки")
	}
	prepared := p.file(p.Paths.DubText, l.ID+".txt")
	words := p.file(p.Paths.Translate, l.ID+".txt")
	wav := p.file(p.Paths.Translate, l.ID+".wav")
	text, err := readTextFile(prepared)
	if err != nil {
		return err
	}
	if text != t.BaseText && text != t.Text {
		return errors.New("подготовленный текст изменился до сохранения правки")
	}
	source, err := p.sourceText(l.ID)
	if err != nil {
		return err
	}
	original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		return err
	}
	subtitle, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil {
		return err
	}
	official := p.references.Russian(l.ID, source) != ""
	if p.voices[l.Character].vector == nil || p.adaptationKey(l, subtitle, original) != old.AdaptSource || p.renderInput(l, source, t.BaseText, original, official) != t.BaseInput {
		return errors.New("исходный звук, субтитр или голос изменился до сохранения правки")
	}
	nextWords := []byte(t.Spoken + "\n")
	nextHash := textDigest(nextWords)
	for path, allowed := range map[string][2]string{words: {t.BaseWords, nextHash}, wav: {t.BaseAudio, t.Audio}} {
		got, err := fileDigest(path)
		if err != nil {
			return err
		}
		if got != allowed[0] && got != allowed[1] {
			return fmt.Errorf("файл изменился до сохранения правки: %s", path)
		}
	}
	audio, err := os.ReadFile(p.reviewPath(l.ID, t.Audio+".wav"))
	if err != nil {
		return err
	}
	if textDigest(audio) != t.Audio {
		return errors.New("повреждён WAV пробного дубля")
	}
	if err = atomicWrite(prepared, []byte(t.Text+"\n")); err != nil {
		return err
	}
	if err = atomicWrite(words, nextWords); err != nil {
		return err
	}
	if err = atomicWrite(wav, audio); err != nil {
		return err
	}
	s := old
	s.Input = p.renderInput(l, source, t.Text, original, official)
	s.Audio, s.Words, s.PhoneticSpelling = t.Audio, nextHash, t.Text != t.Spoken
	s.MaxSpeed, s.Reviewed, s.State = t.Speed, true, "ready"
	p.Progress.Lines[l.ID] = s
	p.summarize()
	if t.Audio != t.BaseAudio {
		p.Progress.Archive = "pending"
	}
	return p.save()
}
