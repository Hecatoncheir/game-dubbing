package dub

import (
	"context"
	"path/filepath"

	"game-dubbing/internal/models"
	ort "github.com/yalue/onnxruntime_go"
)

const accentVersion = "ruaccent-tiny2.1-lexicon-v3"
const legacyAccentVersion = "vosk-0.9/ruaccent-tiny2.1-lexicon-v2"

func accentSignature(text string) string { return signature(accentVersion, text) }

// Синтез и классификатор ударений используют одну среду ONNX и общий словарь.
func (r *recorder) markForTake(ctx context.Context, text string) (string, error) {
	if engineFrom(ctx) == sileroTTS {
		r.close()
		defer r.close()
	}
	if err := r.ensureAccents(ctx); err != nil {
		return "", err
	}
	return r.frontend.markStress(ctx, text, r.chooseStress)
}

// Разметке нужны только словари и классификатор омографов.
func (r *recorder) ensureAccents(ctx context.Context) error {
	if r.initialized {
		return nil
	}
	ctx = models.WithDevice(ctx, models.CPU)
	root, err := models.Root()
	if err != nil {
		return err
	}
	if r.frontend == nil {
		if _, err := models.Accent(ctx); err != nil {
			return err
		}
		v := &accentLexicon{}
		if err := v.loadAccentDictionaries(ctx, filepath.Join(root, "ruaccent")); err != nil {
			return err
		}
		r.frontend = v
	}
	ort.SetSharedLibraryPath(models.RuntimePath(ctx, root))
	if err = ort.InitializeEnvironment(); err != nil {
		return err
	}
	r.initialized = true
	return nil
}

func (p *profile) markPrepared(ctx context.Context) error {
	if p.lineCount(accentStage) == p.lineTotal(accentStage) {
		return nil
	}
	var r recorder
	if err := r.ensureAccents(ctx); err != nil {
		return err
	}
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
			old.PendingAccentInput = p.lineInput(l, english, marked, original, old.Official, old.PresetEngine)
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
