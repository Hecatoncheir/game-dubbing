package dub

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"game-dubbing/internal/activity"
)

type takePhrase struct{ character, text string }
type folderTakes map[takePhrase]map[string]lineSpec

func phraseForTake(l lineSpec, text string) takePhrase {
	return takePhrase{l.Character, strings.Join(strings.Fields(text), " ")}
}

func (takes folderTakes) add(p *profile, l lineSpec) {
	text, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil || text == "" {
		return
	}
	key := phraseForTake(l, text)
	if takes[key] == nil {
		takes[key] = make(map[string]lineSpec)
	}
	takes[key][l.ID] = l
}

func (p *profile) indexFolderTakes(ctx context.Context) (folderTakes, error) {
	takes := folderTakes{}
	for _, l := range p.Lines {
		if err := nextUnit(ctx); err != nil {
			return nil, err
		}
		s := p.Progress.Lines[l.ID]
		if s.State == "ready" && !s.UseOriginal {
			takes.add(p, l)
		}
	}
	return takes, nil
}

type matchingTake struct {
	id       string
	modified time.Time
	audio    []byte
	state    lineState
}

func (p *profile) matchingFolderTake(l lineSpec, key takePhrase, original wavInfo) *matchingTake {
	s := p.Progress.Lines[l.ID]
	if s.State != "ready" || s.UseOriginal {
		return nil
	}
	// После сокращения реплики во время синтеза её прежний ключ в индексе уже устарел.
	text, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil || key != phraseForTake(l, text) {
		return nil
	}
	s = p.inspectLine(l, s)
	if s.State != "ready" {
		return nil
	}
	file := p.file(p.Paths.Translate, l.ID+".wav")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(file)
	if err != nil || textDigest(raw) != s.Audio {
		return nil
	}
	wav, err := readPCM16(raw)
	if err != nil || wav.rate != original.Rate || int64(wav.frames()) != original.Frames || wav.channels != 1 && wav.channels != original.Channels {
		return nil
	}
	return &matchingTake{l.ID, info.ModTime(), raw, s}
}

func (takes folderTakes) newest(ctx context.Context, p *profile, l lineSpec, text string) (*matchingTake, error) {
	key := phraseForTake(l, text)
	group := takes[key]
	if _, own := group[l.ID]; len(group) == 0 || own && len(group) == 1 {
		return nil, nil
	}
	path := p.file(p.Paths.Original, l.ID+".wav")
	var original wavInfo
	if pcm, err := readWave(path); err == nil {
		original = wavInfo{Rate: pcm.rate, Channels: pcm.channels, Frames: int64(pcm.frames())}
	} else if original, err = probe(ctx, path); err != nil {
		return nil, ctx.Err()
	}
	var best *matchingTake
	hasOther := false
	for _, candidate := range group {
		if err := nextUnit(ctx); err != nil {
			return nil, err
		}
		take := p.matchingFolderTake(candidate, key, original)
		if take == nil {
			continue
		}
		hasOther = hasOther || take.id != l.ID
		if best == nil || take.modified.After(best.modified) || take.modified.Equal(best.modified) && take.id < best.id {
			best = take
		}
	}
	if !hasOther {
		return nil, nil
	}
	return best, nil
}

func (p *profile) useFolderTake(ctx context.Context, l lineSpec, old lineState, text string, take *matchingTake) (lineState, error) {
	s := p.inspectLine(l, old)
	if s.Input == "" || !s.Adapted || s.State == "blocked" {
		return old, errors.New("не удалось подтвердить исходные файлы для копирования дубля")
	}
	current, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil || current != text {
		return old, errors.New("подготовленный текст изменился во время выбора дубля")
	}
	if err := ctx.Err(); err != nil {
		return old, err
	}
	if take.id != l.ID {
		err = atomicWriteTime(p.file(p.Paths.Translate, l.ID+".wav"), take.audio, take.modified)
		if err != nil {
			return old, err
		}
		activity.Printf(ctx, "Скопирован готовый дубль · %s → %s\n", take.id, l.ID)
	} else {
		activity.Printf(ctx, "Сохранён самый новый дубль · %s\n", l.ID)
	}
	s.State, s.Audio, s.Words = "ready", take.state.Audio, take.state.Words
	s.PhoneticSpelling = s.Words != textDigest([]byte(text+"\n"))
	s.MaxSpeed, s.Delivery = take.state.MaxSpeed, take.state.Delivery
	s.Reviewed, s.TimingReview = take.state.Reviewed, take.state.TimingReview
	return s, nil
}
