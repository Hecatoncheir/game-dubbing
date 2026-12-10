package dub

import (
	"context"
	"time"
)

type folderEstimate struct {
	copied, kept, synth, resumed, unavailable int
}

type folderProjection struct {
	takes folderTakes
	known map[string]*matchingTake
}

func (plan folderProjection) next(ctx context.Context, p *profile, l lineSpec, key takePhrase, original wavInfo) (string, error) {
	best, err := plan.takes[key].choose(ctx, l.ID, original, func(candidate lineSpec) *matchingTake {
		take, checked := plan.known[candidate.ID]
		if !checked {
			take = p.matchingFolderTake(candidate, key)
			if take != nil {
				take.audio = nil // Для остальных реплик нужны только параметры, без звука.
			}
			plan.known[candidate.ID] = take
		}
		return take
	})
	if err != nil {
		return "", err
	}
	plan.takes.include(l, key)
	if best == nil {
		// Новый монофонический дубль может подойти следующей реплике очереди.
		original.Channels = 1
		plan.known[l.ID] = &matchingTake{id: l.ID, modified: time.Now(), format: original}
		return "", nil
	}
	plan.known[l.ID] = &matchingTake{id: l.ID, modified: best.modified, format: best.format}
	return best.id, nil
}

// Прогноз работает на собственной копии прогресса. Выбор дубля тот же,
// что при озвучке, но вместо записи WAV запоминаются только его параметры.
func estimateFolders(ctx context.Context, root string, tree *dubFolders, dirs []string, reuse bool, progress func(int)) (folderEstimate, error) {
	p, err := readProfile(root, "render")
	if err != nil {
		return folderEstimate{}, err
	}
	return p.estimateFolders(ctx, tree, dirs, reuse, progress)
}

func (p *profile) estimateFolders(ctx context.Context, tree *dubFolders, dirs []string, reuse bool, progress func(int)) (folderEstimate, error) {
	var counts folderEstimate
	lines := tree.lines(p, dirs...)
	var completed map[string]string
	if tree.scope == allPrepared {
		completed = p.Progress.FolderRuns[folderRunKey(dirs)]
	}
	pending, _, err := p.pendingFolderLines(ctx, lines, completed, reuse)
	if err != nil {
		return counts, err
	}
	counts.resumed = len(lines) - len(pending)
	plan := folderProjection{known: make(map[string]*matchingTake)}
	if reuse && len(pending) > 0 {
		plan.takes, err = p.indexFolderTakes(ctx)
		if err != nil {
			return counts, err
		}
	}
	for i, l := range pending {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		if progress != nil {
			progress(counts.resumed + i)
		}
		text, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
		if err != nil || text == "" || p.voices[l.Character].err != nil || p.checkOutputFolder(l.ID) != nil {
			counts.unavailable++
			continue
		}
		original, err := originalTakeFormat(ctx, p.file(p.Paths.Original, l.ID+".wav"))
		if err != nil {
			counts.unavailable++
			continue
		}
		if !reuse {
			counts.synth++
			continue
		}
		text, _, err = p.folderWording(l, text)
		if err != nil {
			counts.unavailable++
			continue
		}
		source, err := plan.next(ctx, p, l, phraseForTake(l, text), original)
		if err != nil {
			return counts, err
		}
		switch source {
		case "":
			counts.synth++
		case l.ID:
			counts.kept++
		default:
			counts.copied++
		}
	}
	return counts, ctx.Err()
}
