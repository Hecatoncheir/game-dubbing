package dub

import (
	"context"
	"path/filepath"

	"game-dubbing/internal/models"
	ort "github.com/yalue/onnxruntime_go"
)

func accentSignature(text string) string { return signature("vosk-0.9/ruaccent-tiny2.1-v1", text) }

// Разметка готовых файлов требует словаря и классификатора, без голосовых графов.
func (p *profile) markPrepared(ctx context.Context) error {
	if p.lineCount(accentStage) == p.Progress.Adapted {
		return nil
	}
	ctx = models.WithDevice(ctx, models.CPU)
	root, err := models.Accent(ctx)
	if err != nil {
		return err
	}
	var r recorder
	r.frontend, err = loadVoskText(filepath.Join(root, voskModelDir))
	if err != nil {
		return err
	}
	ort.SetSharedLibraryPath(models.RuntimePath(ctx, root))
	if err = ort.InitializeEnvironment(); err != nil {
		return err
	}
	r.initialized = true
	defer r.close()
	return p.processLines(ctx, lineStep{accentStage, func(line lineSpec) (lineState, error) {
		path := p.file(p.Paths.DubText, line.ID+".txt")
		previous, err := readTextFile(path)
		if err != nil {
			return lineState{}, err
		}
		marked, err := r.frontend.markStress(ctx, p.spokenText(previous), r.chooseStress)
		if err != nil {
			return lineState{}, err
		}
		return p.storeAccents(line, path, previous, marked)
	}})
}

func (p *profile) storeAccents(l lineSpec, path, previous, marked string) (lineState, error) {
	old := p.Progress.Lines[l.ID]
	old.AccentText = accentSignature(marked)
	if previous != marked {
		if old.State == "ready" && !old.UseOriginal {
			english, err := p.sourceText(l.ID)
			if err != nil {
				return old, err
			}
			original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
			if err != nil {
				return old, err
			}
			// Сначала фиксируем новое ожидаемое состояние. При остановке между двумя
			// атомарными записями inspectLine сможет подтвердить текст и прежний WAV.
			old.PendingAccentInput = p.renderInput(l, english, marked, original, old.Official)
			p.Progress.Lines[l.ID] = old
			if err = p.save(); err != nil {
				return old, err
			}
		}
		if err := atomicWrite(path, []byte(marked+"\n")); err != nil {
			return old, err
		}
	}
	return p.inspectLine(l, old), nil
}
