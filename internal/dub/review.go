package dub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"game-dubbing/internal/platform"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const reviewSpeed = 1.5
const reviewDir = ".dub-review"

// Остальные непустые значения выбора — SHA-256 прослушанной пробы.
const originalChoice = "original"

type reviewItem struct {
	line         lineSpec
	input, audio string
	speed        float64
	delivery     deliveryMode
	timing       string
}

func reviewReason(speed float64, delivery deliveryMode, timing string) string {
	var reasons []string
	if timing != "" {
		reasons = append(reasons, timing)
	}
	if speed >= reviewSpeed || timing != "" && speed > 1 {
		reasons = append(reasons, fmt.Sprintf("ускорение %.2f×", speed))
	}
	if delivery == unclearSpeech {
		reasons = append(reasons, "возможен шёпот")
	}
	return strings.Join(reasons, " · ")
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
		if s.State == "ready" && !s.Reviewed && reviewReason(speed, s.Delivery, s.TimingReview) != "" {
			rows = append(rows, reviewItem{line: l, input: s.Input, audio: s.Audio, speed: speed, delivery: s.Delivery, timing: s.TimingReview})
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
	fmt.Printf("%s · Требуют прослушивания: %d\n", p.Game, len(rows))
	for _, row := range rows {
		fmt.Printf("  %s  %s · %s\n", reviewReason(row.speed, row.delivery, row.timing), row.line.Character, row.line.ID)
	}
	return nil
}

func openProfileLock(root string) (*os.File, error) {
	f, err := platform.ProfileLockFile(root)
	if err != nil {
		return nil, err
	}
	if err = platform.TryLock(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("профиль занят: %w", err)
	}
	return f, nil
}

func lockProfile(root, stage string) (*profile, *os.File, error) {
	f, err := openProfileLock(root)
	if err != nil {
		return nil, nil, err
	}
	p, err := readProfile(root, stage)
	if err == nil && stage != "subtitles" {
		err = p.migrateCharacterFiles()
	}
	// Переносим старую контрольную точку до изменения файлов очередной реплики.
	if err == nil && stage != "subtitles" && p.Progress.Details == "" && len(p.Progress.Lines) > 0 {
		err = p.save()
	}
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
	Prompt                                        string       `json:",omitempty"`
	Basis                                         *takeBasis   `json:",omitempty"`
	Engine                                        string       `json:",omitempty"`
	Delivery                                      deliveryMode `json:",omitempty"`
	ID, BaseInput, BaseAudio, BaseWords, BaseText string
	Text, Spoken, Audio                           string
	Speed                                         float64
	UseOriginal                                   bool `json:",omitempty"`
	Linked                                        bool `json:",omitempty"`
}

type reviewIntent struct {
	reviewTake
	Related  []reviewTake `json:",omitempty"`
	TextEdit *dubTextEdit `json:",omitempty"`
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
	if t.UseOriginal || !validTake(t) {
		return nil, errors.New("повреждены данные пробного дубля")
	}
	return &t, nil
}

func textDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func validTake(t reviewTake) bool {
	if !localPath(t.ID) || len(t.Audio) != 64 || strings.Trim(t.Audio, "0123456789abcdef") != "" {
		return false
	}
	if t.UseOriginal {
		return t.Basis != nil || t.BaseAudio != "" && t.BaseInput != ""
	}
	return t.Text != "" && t.Spoken != "" && t.Speed >= 1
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

func prepareReview(ctx context.Context, root string, item reviewItem, text string, forceWhisper bool) error {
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
	t := reviewTake{ID: id, BaseInput: s.Input, BaseAudio: s.Audio, BaseWords: s.Words, BaseText: before, Text: text, Engine: presetEngineID(engineFrom(ctx).id())}
	err = withRAM(ctx, func(ctx context.Context) error {
		var r recorder
		if err := r.ensureAccents(ctx); err != nil {
			return err
		}
		t.Text, err = r.frontend.markStress(ctx, p.spokenText(text), r.chooseStress)
		r.close()
		if err != nil {
			return err
		}
		return resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
			defer p.closeCosy()
			if err := p.prepareTakeAdapters(ctx, item.line.Character); err != nil {
				return err
			}
			var err error
			t.Spoken, t.Speed, err = p.recordTake(ctx, item.line, t.Text, wav, options{delivery: &t.Delivery, forceWhisper: forceWhisper})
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

func acceptReview(root string, item reviewItem, choice string) error {
	p, lock, err := lockProfile(root, "render")
	if err != nil {
		return err
	}
	defer lock.Close()
	id := item.line.ID
	var originalHash string
	if choice == originalChoice {
		originalHash, err = fileDigest(p.file(p.Paths.Original, id+".wav"))
		if err != nil {
			return err
		}
	}
	s, err := p.reviewState(item)
	if err != nil {
		return err
	}
	switch choice {
	case originalChoice:
		return p.commitReview(reviewTake{ID: id, BaseInput: s.Input, BaseAudio: s.Audio, BaseWords: s.Words, Audio: originalHash, UseOriginal: true})
	case "":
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
	if t == nil || t.BaseWords != s.Words || signature(t) != choice {
		return errors.New("пробный дубль изменился. Прослушайте его ещё раз")
	}
	if hash, err := fileDigest(p.reviewPath(id, t.Audio+".wav")); err != nil || hash != t.Audio {
		return errors.New("не удалось подтвердить WAV пробного дубля")
	}
	return p.commitReview(*t)
}

func (p *profile) commitReview(t reviewTake) error {
	return p.commitReviewSet(t, nil)
}

func (p *profile) checkTakeText(t reviewTake) error {
	if !t.UseOriginal {
		subtitle, err := optionalText(p.file(p.Paths.TranslateText, t.ID+".txt"))
		if err != nil {
			return err
		}
		if addedDubEcho(subtitle, t.Text) || t.Spoken != t.Text && addedDubEcho(subtitle, t.Spoken) {
			return fmt.Errorf("%w: %s", errUnusableTake, echoProblem)
		}
	}
	return nil
}

func (p *profile) commitReviewSet(t reviewTake, related []reviewTake) error {
	if err := p.checkTakeText(t); err != nil {
		return err
	}
	intent := reviewIntent{reviewTake: t, Related: related}
	if err := saveJSON(p.file(reviewDir, "accepting.json"), intent); err != nil {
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
	var pending reviewIntent
	if err = json.Unmarshal(raw, &pending); err != nil {
		return err
	}
	if p.references == nil {
		if err = p.loadSubtitles(); err != nil {
			return err
		}
	}
	if pending.TextEdit != nil {
		if err := p.applyDubText(*pending.TextEdit); err != nil {
			return err
		}
		return os.Remove(intent)
	}
	takes := append([]reviewTake{pending.reviewTake}, pending.Related...)
	for _, t := range takes {
		if !validTake(t) {
			return errors.New("повреждены данные принятого дубля")
		}
		l, err := p.findLine(t.ID)
		if err != nil {
			return err
		}
		if err := p.applyTake(l, t); err != nil {
			return err
		}
	}
	if err := os.Remove(intent); err != nil {
		return err
	}
	for _, t := range takes {
		_ = os.RemoveAll(p.reviewPath(t.ID, ""))
	}
	return nil
}

func (p *profile) applyTake(l lineSpec, t reviewTake) error {
	if t.Basis != nil {
		return p.applyNamedTake(l, t)
	}
	p.inspectVoices()
	old := p.Progress.Lines[l.ID]
	if old.Audio == t.Audio && old.Reviewed && old.UseOriginal == t.UseOriginal && p.inspectLine(l, old).State == "ready" {
		return p.save()
	}
	if old.Input != t.BaseInput || old.Audio != t.BaseAudio || old.Words != t.BaseWords {
		return errors.New("готовый дубль изменился до сохранения правки")
	}
	if err := p.migrateSpoken(l.ID); err != nil {
		return err
	}
	wav := p.file(p.Paths.Translate, l.ID+".wav")
	got, err := fileDigest(wav)
	if err != nil {
		return err
	}
	if got != t.BaseAudio && got != t.Audio {
		return fmt.Errorf("файл изменился до сохранения правки: %s", wav)
	}
	if t.UseOriginal {
		if err := copyReviewWAV(p.file(p.Paths.Original, l.ID+".wav"), wav, t.Audio); err != nil {
			return err
		}
		old.UseOriginal, old.Words, old.PhoneticSpelling = true, "", false
		old.PresetEngine = ""
		old.MaxSpeed, old.Delivery = 1, ordinarySpeech
		return p.saveReviewed(t, old)
	}
	return p.applyCandidate(l, t, old, wav)
}

func copyReviewWAV(source, output, hash string) error {
	audio, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if textDigest(audio) != hash {
		return fmt.Errorf("WAV изменился после выбора: %s", source)
	}
	return atomicWrite(output, audio)
}

func (p *profile) applyCandidate(l lineSpec, t reviewTake, old lineState, wav string) error {
	prepared := p.file(p.Paths.DubText, l.ID+".txt")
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
	if old.PresetEngine == "" && p.voices[l.Character].vector == nil || p.adaptationKey(l, subtitle, original) != old.AdaptSource ||
		p.lineInput(l, source, t.BaseText, original, official, old.PresetEngine) != t.BaseInput {
		return errors.New("исходный звук, субтитр или голос изменился до сохранения правки")
	}
	if err := copyReviewWAV(p.reviewPath(l.ID, t.Audio+".wav"), wav, t.Audio); err != nil {
		return err
	}
	if err = atomicWrite(prepared, []byte(t.Text+"\n")); err != nil {
		return err
	}
	old.PresetEngine = presetEngineID(t.Engine)
	old.Input = p.lineInput(l, source, t.Text, original, official, old.PresetEngine)
	old.Words, old.PhoneticSpelling = textDigest([]byte(t.Spoken+"\n")), t.Text != t.Spoken
	old.MaxSpeed, old.Delivery = t.Speed, t.Delivery
	return p.saveReviewed(t, old)
}

func (p *profile) saveReviewed(t reviewTake, s lineState) error {
	s.TimingReview = ""
	s.Reviewed, s.State, s.Audio = true, "ready", t.Audio
	p.Progress.Lines[t.ID] = s
	p.summarize()
	if t.Audio != t.BaseAudio {
		p.Progress.Archive = "pending"
	}
	return p.save()
}
