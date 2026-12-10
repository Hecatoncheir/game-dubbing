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
type takeGroup map[string]lineSpec
type folderTakes map[takePhrase]takeGroup

func (g takeGroup) hasAlternative(id string) bool {
	_, own := g[id]
	return len(g) > 1 || len(g) == 1 && !own
}

func phraseForTake(l lineSpec, text string) takePhrase {
	return takePhrase{l.Character, strings.Join(strings.Fields(text), " ")}
}

func (takes folderTakes) add(p *profile, l lineSpec) {
	text, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil || text == "" {
		return
	}
	takes.include(l, phraseForTake(l, text))
}

func (takes folderTakes) include(l lineSpec, key takePhrase) {
	if takes[key] == nil {
		takes[key] = takeGroup{}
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
	format   wavInfo
}

func (p *profile) matchingFolderTake(l lineSpec, key takePhrase) *matchingTake {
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
	if err != nil {
		return nil
	}
	return &matchingTake{l.ID, info.ModTime(), raw, s, pcmFormat(wav)}
}

func pcmFormat(w pcm16) wavInfo {
	return wavInfo{Rate: w.rate, Channels: w.channels, Frames: int64(w.frames())}
}

func originalTakeFormat(ctx context.Context, path string) (wavInfo, error) {
	if pcm, err := readWave(path); err == nil {
		return pcmFormat(pcm), nil
	}
	return probe(ctx, path)
}

func sameDubFormat(dub, original wavInfo) bool {
	return dub.Rate == original.Rate && dub.Frames == original.Frames &&
		(dub.Channels == 1 || dub.Channels == original.Channels)
}

func (takes folderTakes) newest(ctx context.Context, p *profile, l lineSpec, text string) (*matchingTake, error) {
	key := phraseForTake(l, text)
	group := takes[key]
	if !group.hasAlternative(l.ID) {
		return nil, nil
	}
	original, err := originalTakeFormat(ctx, p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		return nil, ctx.Err()
	}
	return group.choose(ctx, l.ID, original, func(candidate lineSpec) *matchingTake {
		return p.matchingFolderTake(candidate, key)
	})
}

func (group takeGroup) choose(ctx context.Context, id string, original wavInfo, lookup func(lineSpec) *matchingTake) (*matchingTake, error) {
	if !group.hasAlternative(id) {
		return nil, nil
	}
	var best *matchingTake
	hasOther := false
	for _, candidate := range group {
		if err := nextUnit(ctx); err != nil {
			return nil, err
		}
		take := lookup(candidate)
		if take == nil {
			continue
		}
		if !sameDubFormat(take.format, original) {
			continue
		}
		hasOther = hasOther || take.id != id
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
	old.PresetEngine = take.state.PresetEngine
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
