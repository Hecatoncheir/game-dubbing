package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (t lineTexts) forDub() string {
	for _, value := range []string{t.Prepared, t.Translation, t.Official} {
		if value != "" {
			return value
		}
	}
	return ""
}

func (p *profile) linkedDubs(l lineSpec, old lineTexts) ([]lineSpec, error) {
	if old.forDub() == "" {
		return nil, nil
	}
	key := phraseForTake(l, old.forDub())
	var linked []lineSpec
	for _, other := range p.Lines {
		if other.ID == l.ID || other.Character != l.Character {
			continue
		}
		text, err := p.texts(other.ID)
		if err != nil {
			return nil, err
		}
		if phraseForTake(other, text.forDub()) == key {
			linked = append(linked, other)
		}
	}
	return linked, nil
}

func (p *profile) stagedTake(t reviewTake) string {
	group := "mcp"
	if t.Linked {
		group = "linked"
	}
	return p.reviewPath(t.ID, filepath.Join(group, t.Audio+".wav"))
}

func (p *profile) stageLinkedTakes(ctx context.Context, anchor lineSpec, old lineTexts, take reviewTake) (related []reviewTake, err error) {
	lines, err := p.linkedDubs(anchor, old)
	if err != nil || len(lines) == 0 {
		return nil, err
	}
	source := p.stagedTake(take)
	format, err := originalTakeFormat(ctx, source)
	if err != nil {
		return nil, err
	}
	audio, err := os.ReadFile(source)
	if err != nil {
		return nil, err
	}
	// Пока журнал не записан, эти WAV не участвуют ни в прослушивании, ни в упаковке.
	var staged []string
	defer func() {
		if err != nil {
			for _, name := range staged {
				_ = os.Remove(name)
			}
		}
	}()
	for _, l := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next := take
		next.ID, next.Linked = l.ID, true
		if err := p.checkOutputFolder(l.ID); err != nil {
			return nil, err
		}
		b, _, err := p.takeBasis(l)
		if err != nil {
			return nil, err
		}
		next.Basis = &b
		if err := p.checkTakeText(next); err != nil {
			return nil, fmt.Errorf("%s: %w", l.ID, err)
		}
		ref := p.file(p.Paths.Original, l.ID+".wav")
		target, err := originalTakeFormat(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", l.ID, err)
		}
		wav := audio
		if !sameDubFormat(format, target) {
			downmix := format.Channels > 1 && format.Channels != target.Channels
			wav, err = fitLinkedDub(ctx, source, ref, downmix, &next)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", l.ID, err)
			}
		}
		next.Audio = textDigest(wav)
		name := p.stagedTake(next)
		if err := atomicWrite(name, wav); err != nil {
			return nil, err
		}
		staged = append(staged, name)
		related = append(related, next)
	}
	return related, nil
}

func fitLinkedDub(ctx context.Context, source, reference string, downmix bool, take *reviewTake) ([]byte, error) {
	dir, err := os.MkdirTemp("", "dub-linked-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if downmix {
		mono := filepath.Join(dir, "mono.wav")
		if err := runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", source, "-ac", "1", "-c:a", "pcm_s16le", mono); err != nil {
			return nil, err
		}
		source = mono
	}
	output := filepath.Join(dir, "dub.wav")
	speed := 1.0
	if err := render(ctx, options{
		reference: reference, output: output, text: take.Spoken,
		previous: source, noIntonation: true, maxSpeed: &speed,
	}); err != nil {
		return nil, err
	}
	take.Speed *= speed
	return os.ReadFile(output)
}

type dubTextArg struct {
	Game     string `json:"game"`
	ID       string `json:"id"`
	Text     string `json:"text"`
	Revision string `json:"revision"`
}

type dubTextTarget struct {
	ID    string
	Basis takeBasis
}

type dubTextEdit struct {
	Text    string
	Targets []dubTextTarget
}

func (a dubbingMCP) saveDubText(ctx context.Context, in dubTextArg) (object, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" || strings.ContainsAny(text, "\r\n") {
		return nil, errors.New("укажите однострочный текст дубля")
	}
	root, err := a.root(in.Game)
	if err != nil {
		return nil, err
	}
	p, lock, err := lockProfile(root, "render")
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	l, err := p.findLine(in.ID)
	if err != nil {
		return nil, err
	}
	basis, old, err := p.takeBasis(l)
	if err != nil {
		return nil, err
	}
	if signature(basis) != in.Revision {
		return nil, errors.New("реплика изменилась, заново откройте её в студии")
	}
	if text == old.Prepared {
		return object{"updated_ids": []string{}}, nil
	}
	lines, err := p.linkedDubs(l, old)
	if err != nil {
		return nil, err
	}
	edit := dubTextEdit{Text: text}
	updated := make([]string, 0, len(lines)+1)
	for _, target := range append([]lineSpec{l}, lines...) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := p.checkLineDirectory(p.Paths.DubText, target.ID); err != nil {
			return nil, err
		}
		base, texts, err := p.takeBasis(target)
		if err != nil {
			return nil, err
		}
		if addedDubEcho(texts.Translation, text) {
			return nil, fmt.Errorf("%s: %s", target.ID, echoProblem)
		}
		edit.Targets = append(edit.Targets, dubTextTarget{target.ID, base})
		updated = append(updated, target.ID)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := saveJSON(p.file(reviewDir, "accepting.json"), reviewIntent{TextEdit: &edit}); err != nil {
		return nil, err
	}
	if err := p.resumeReview(); err != nil {
		return nil, err
	}
	return object{"updated_ids": updated}, nil
}

func (p *profile) applyDubText(edit dubTextEdit) error {
	if edit.Text == "" || len(edit.Targets) == 0 {
		return errors.New("повреждены данные сохранения текста")
	}
	if p.Progress.Lines == nil {
		p.Progress.Lines = map[string]lineState{}
	}
	for _, target := range edit.Targets {
		l, err := p.findLine(target.ID)
		if err != nil {
			return err
		}
		current, texts, err := p.takeBasis(l)
		if err != nil {
			return err
		}
		base := target.Basis
		if current.Inputs != base.Inputs || current.WAV != base.WAV ||
			(current.Prepared != base.Prepared && current.Prepared != edit.Text) {
			return fmt.Errorf("%s: исходники изменились после сохранения правки", target.ID)
		}
		if err := p.checkLineDirectory(p.Paths.DubText, l.ID); err != nil {
			return err
		}
		if current.Prepared != edit.Text {
			if err := atomicWrite(p.file(p.Paths.DubText, l.ID+".txt"), []byte(edit.Text+"\n")); err != nil {
				return err
			}
		}
		original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
		if err != nil {
			return err
		}
		s := p.Progress.Lines[l.ID]
		s.AdaptSource = p.adaptationKey(l, texts.Translation, original)
		s.State, s.Adapted, s.Translated = "pending_dub", true, true
		s.Input, s.AccentText, s.PendingAccentInput = "", "", ""
		s.Reviewed, s.UseOriginal = false, false
		p.Progress.Lines[l.ID] = s
	}
	p.Progress.Archive = "pending"
	p.summarize()
	return p.save()
}
