package dub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Основание выбора включает также фактические файлы, когда они ещё не попали в прогресс.
type takeBasis struct{ Inputs, Prepared, WAV string }

func (p *profile) takeBasis(l lineSpec) (takeBasis, lineTexts, error) {
	var b takeBasis
	t, err := p.texts(l.ID)
	if err != nil {
		return b, t, err
	}
	if p.voices == nil {
		p.voices = map[string]characterFiles{}
	}
	if p.Progress.Characters == nil {
		p.Progress.Characters = map[string]string{}
	}
	p.inspectVoice(l.Character)
	orig, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		return b, t, err
	}
	b.Inputs = signature(p.renderInput(l, t.Source, "", orig, t.Official != ""), p.Characters[l.Character], p.Pronunciations, t.Translation, t.Official, p.adaptationKey(l, t.Translation, orig))
	b.Prepared = t.Prepared
	b.WAV, err = fileDigest(p.file(p.Paths.Translate, l.ID+".wav"))
	if os.IsNotExist(err) {
		err = nil
	}
	return b, t, err
}

func compareLine(ctx context.Context, root string, r jobRequest, yield func(takeResult)) error {
	p, lock, err := lockProfile(root, "render")
	if err != nil {
		return err
	}
	defer lock.Close()
	l, err := p.findLine(r.ID)
	if err != nil {
		return err
	}
	for i, v := range r.Variants {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, "Пробные дубли", i, len(r.Variants), l.ID)
		selected, err := modelOptions(ctx, v.Engine, r.Start.Device)
		if err != nil {
			return err
		}
		var result takeResult
		err = withRAM(selected, func(ctx context.Context) error {
			var e error
			result, e = p.makeVariant(ctx, l, v, i, len(r.Variants))
			return e
		})
		if err != nil {
			return fmt.Errorf("проба %d (%s): %w", i+1, v.Engine, err)
		}
		yield(result)
	}
	activity.Step(ctx, "Пробные дубли", len(r.Variants), len(r.Variants), "")
	return nil
}

func (p *profile) makeVariant(ctx context.Context, l lineSpec, v variant, index, total int) (takeResult, error) {
	var result takeResult
	// Подготовка голосов использует ту же таблицу отпечатков, что и пакетная озвучка.
	if _, _, err := p.takeBasis(l); err != nil {
		return result, err
	}
	dir := p.reviewPath(l.ID, "mcp")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return result, err
	}
	temp, err := os.MkdirTemp(dir, ".take-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(temp)
	wav := filepath.Join(temp, "take.wav")
	t := reviewTake{ID: l.ID, Engine: v.Engine}
	err = resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
		defer p.closeCosy()
		if err := p.prepareFolderVoices(ctx, []string{l.Character}); err != nil {
			return err
		}
		if err := p.prepareTakeAdapters(ctx, l.Character); err != nil {
			return err
		}
		b, texts, err := p.takeBasis(l)
		if err != nil {
			return err
		}
		t.Basis = &b
		activity.Step(ctx, "Пробные дубли", index, total, l.ID+" · "+v.Engine)
		text := strings.TrimSpace(v.Text)
		for _, s := range []string{texts.Prepared, texts.Translation, texts.Official} {
			if text == "" {
				text = s
			}
		}
		if text == "" {
			return errors.New("укажите русский текст пробы")
		}
		var r recorder
		t.Text, err = r.markForTake(ctx, p.spokenText(text))
		r.close()
		if err != nil {
			return err
		}
		t.Spoken, t.Speed, err = p.recordTake(ctx, l, t.Text, wav, options{delivery: &t.Delivery, forceWhisper: v.Whisper, enginePrompt: &t.Prompt})
		if t.Prompt == "" {
			t.Prompt = engineFrom(ctx).prompt(t.Spoken, texts.Translation)
		}
		return err
	})
	if err != nil {
		return result, err
	}
	t.Audio, err = fileDigest(wav)
	if err != nil {
		return result, err
	}
	path := filepath.Join(dir, t.Audio+".wav")
	if err = os.Rename(wav, path); err != nil {
		return result, err
	}
	id := signature(t)
	if err = writeTake(filepath.Join(dir, id+".json"), t); err != nil {
		return result, err
	}
	return t.result(id, path), nil
}

func (t reviewTake) result(id, path string) takeResult {
	return takeResult{Take: id, Engine: t.Engine, Spoken: t.Spoken, Prompt: t.Prompt, Revision: signature(*t.Basis), WAV: path, Speed: t.Speed}
}
func (p *profile) availableTakes(id string, b takeBasis) ([]takeResult, error) {
	dir := p.reviewPath(id, "mcp")
	out := []takeResult{}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range entries {
		key, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok {
			continue
		}
		t, err := p.namedTake(id, key)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if *t.Basis == b {
			out = append(out, t.result(key, filepath.Join(dir, t.Audio+".wav")))
		}
	}
	return out, nil
}

func (p *profile) namedTake(id, choice string) (reviewTake, error) {
	var t reviewTake
	if !hexID(choice, 64) {
		return t, errors.New("укажите ID пробы, original или current")
	}
	if err := readJSON(p.reviewPath(id, filepath.Join("mcp", choice+".json")), &t); err != nil {
		return t, err
	}
	if t.ID != id || t.Basis == nil || !validTake(t) || signature(t) != choice {
		return t, errors.New("данные пробы не совпадают с её ID")
	}
	return t, nil
}

func (a dubbingMCP) selectTake(ctx context.Context, in choiceArg) (object, error) {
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
	b, old, err := p.takeBasis(l)
	if err != nil {
		return nil, err
	}
	if signature(b) != in.Revision {
		return nil, errors.New("реплика изменилась, заново откройте get_line и прослушайте WAV")
	}
	if p.Progress.Lines == nil {
		p.Progress.Lines = map[string]lineState{}
	}
	updated := []string{l.ID}
	switch in.Take {
	case "current":
		s := p.inspectLine(l, p.Progress.Lines[l.ID])
		if s.State != "ready" || s.Audio != b.WAV {
			return nil, errors.New("готовый дубль отсутствует или устарел")
		}
		s.Reviewed = true
		p.Progress.Lines[l.ID] = s
		p.summarize()
		if err = p.save(); err == nil {
			os.RemoveAll(p.reviewPath(l.ID, ""))
		}
	case "original":
		hash, e := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
		if e != nil {
			return nil, e
		}
		err = p.commitReview(reviewTake{ID: l.ID, Audio: hash, UseOriginal: true, Basis: &b})
	default:
		t, e := p.namedTake(l.ID, in.Take)
		if e != nil {
			return nil, e
		}
		if *t.Basis != b {
			return nil, errors.New("исходники пробы устарели, запишите новую пробу")
		}
		hash, e := fileDigest(p.reviewPath(l.ID, filepath.Join("mcp", t.Audio+".wav")))
		if e != nil || hash != t.Audio {
			return nil, errors.New("не удалось подтвердить WAV пробы")
		}
		if err := p.checkTakeText(t); err != nil {
			return nil, err
		}
		var related []reviewTake
		if in.Propagate {
			related, err = p.stageLinkedTakes(ctx, l, old, t)
			if err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err = p.commitReviewSet(t, related)
		for _, other := range related {
			updated = append(updated, other.ID)
		}
	}
	if err != nil {
		return nil, err
	}
	return object{"id": l.ID, "accepted": in.Take, "wav": p.file(p.Paths.Translate, l.ID+".wav"), "updated_ids": updated}, nil
}

// Намерение уже сохранено в accepting.json. При перезапуске каждый выходной
// файл может быть либо прежним, либо уже заменённым на принятый.
func (p *profile) applyNamedTake(l lineSpec, t reviewTake) error {
	b, texts, err := p.takeBasis(l)
	if err != nil {
		return err
	}
	if b.Inputs != t.Basis.Inputs || b.WAV != t.Basis.WAV && b.WAV != t.Audio || b.Prepared != t.Basis.Prepared && (t.UseOriginal || b.Prepared != t.Text) {
		return errors.New("исходники или выходные файлы изменились после выбора дубля")
	}
	if err = p.checkOutputFolder(l.ID); err != nil {
		return err
	}
	if !t.UseOriginal {
		if err := p.checkLineDirectory(p.Paths.DubText, l.ID); err != nil {
			return err
		}
	}
	if err = p.migrateSpoken(l.ID); err != nil {
		return err
	}
	original := p.file(p.Paths.Original, l.ID+".wav")
	origHash, err := fileDigest(original)
	if err != nil {
		return err
	}
	src := p.stagedTake(t)
	if t.UseOriginal {
		src = original
	}
	if b.WAV != t.Audio {
		if err = copyReviewWAV(src, p.file(p.Paths.Translate, l.ID+".wav"), t.Audio); err != nil {
			return err
		}
	}
	if p.Progress.Lines == nil {
		p.Progress.Lines = map[string]lineState{}
	}
	s := p.Progress.Lines[l.ID]
	s.Audio = t.Audio
	s.UseOriginal = t.UseOriginal
	s.PresetEngine = presetEngineID(t.Engine)
	s.PendingAccentInput = ""
	if t.UseOriginal {
		s.Words = ""
		s.PhoneticSpelling = false
		s.MaxSpeed = 1
		s.Delivery = ordinarySpeech
	} else {
		if b.Prepared != t.Text {
			if err = atomicWrite(p.file(p.Paths.DubText, l.ID+".txt"), []byte(t.Text+"\n")); err != nil {
				return err
			}
		}
		s.AdaptSource = p.adaptationKey(l, texts.Translation, origHash)
		s.AccentText = accentSignature(t.Text)
		s.Input = p.lineInput(l, texts.Source, t.Text, origHash, texts.Official != "", s.PresetEngine)
		s.Words = textDigest([]byte(t.Spoken + "\n"))
		s.PhoneticSpelling = t.Text != t.Spoken
		s.MaxSpeed = t.Speed
		s.Delivery = t.Delivery
	}
	s = p.inspectLine(l, s)
	if s.State != "ready" {
		return errors.New("после выбора не удаётся подтвердить готовый дубль")
	}
	t.BaseAudio = t.Basis.WAV
	return p.saveReviewed(t, s)
}

func (a dubbingMCP) audio(ctx context.Context, _ *mcp.CallToolRequest, in audioArg) (*mcp.CallToolResult, any, error) {
	p, err := a.profile(in.Game)
	if err != nil {
		return nil, nil, err
	}
	if _, err = p.findLine(in.ID); err != nil {
		return nil, nil, err
	}
	var path string
	switch in.Take {
	case "original":
		path = p.file(p.Paths.Original, in.ID+".wav")
	case "current":
		path = p.file(p.Paths.Translate, in.ID+".wav")
	default:
		t, e := p.namedTake(in.ID, in.Take)
		if e != nil {
			return nil, nil, e
		}
		path = p.reviewPath(in.ID, filepath.Join("mcp", t.Audio+".wav"))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, errors.New("ожидался файл WAV")
	}
	contents := []mcp.Content{&mcp.TextContent{Text: path}}
	const maxAudio = 12 << 20
	if st.Size() <= maxAudio {
		b, err := io.ReadAll(io.LimitReader(f, maxAudio+1))
		if err != nil {
			return nil, nil, err
		}
		if len(b) <= maxAudio {
			contents = append(contents, &mcp.AudioContent{MIMEType: "audio/wav", Data: b})
		}
	}
	return &mcp.CallToolResult{Content: contents}, nil, nil
}
