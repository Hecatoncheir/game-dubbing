package dub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"game-dubbing/internal/activity"
)

const encoderSHA = "3dd4918cab90e1acf7fa5c6f7539c27710e7a3cdfba550468c5ea49399178bf7"

type voicePrint struct {
	Encoder   string    `json:"encoder_sha256"`
	Reference string    `json:"reference_sha256"`
	Vector    []float32 `json:"embedding"`
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func atomicWrite(path string, data []byte) error {
	return atomicWriteTime(path, data, time.Time{})
}

func atomicWriteTime(path string, data []byte, modified time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if !modified.IsZero() {
		if err := os.Chtimes(f.Name(), modified, modified); err != nil {
			return err
		}
	}
	return os.Rename(f.Name(), path)
}

type characterFiles struct {
	referenceHash, fingerprintHash string
	vector                         []float32
	err                            error
}

func validVector(v []float32) bool {
	if len(v) != 256 {
		return false
	}
	nonzero := false
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return false
		}
		nonzero = nonzero || x != 0
	}
	return nonzero
}

func (p *profile) characterFiles(name string, c character) characterFiles {
	var files characterFiles
	files.referenceHash, files.err = fileDigest(p.file(p.Paths.Original, c.Reference))
	if files.err != nil {
		return files
	}
	raw, err := os.ReadFile(p.file(p.Paths.Characters, c.Fingerprint))
	if os.IsNotExist(err) && p.hasLegacyFingerprint(name, c) {
		raw, err = os.ReadFile(p.file(p.Paths.Characters, name+".json"))
	}
	if os.IsNotExist(err) {
		return files
	}
	if err != nil {
		files.err = err
		return files
	}
	var fp voicePrint
	if json.Unmarshal(raw, &fp) == nil && fp.Encoder == encoderSHA && fp.Reference == files.referenceHash && validVector(fp.Vector) {
		files.vector = fp.Vector
		files.fingerprintHash = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	return files
}

func (r *recorder) characterVoice(ctx context.Context, reference string) ([]float32, error) {
	wave, err := readVoice(ctx, reference)
	if err != nil {
		return nil, err
	}
	spec, err := spectrogram(wave)
	if err != nil {
		return nil, err
	}
	v, err := r.embedding(ctx, spec)
	if err != nil {
		return nil, err
	}
	if !validVector(v) {
		return nil, fmt.Errorf("неверный отпечаток для %s", reference)
	}
	return v, nil
}

func (p *profile) prepareCharacter(ctx context.Context, name string, r *recorder) error {
	files := p.voices[name]
	if files.err != nil {
		return files.err
	}
	if files.vector != nil {
		return nil
	}
	if !r.initialized && r.startErr == nil {
		r.startErr = r.start(ctx, true, 0)
	}
	if r.startErr != nil {
		return r.startErr
	}
	c := p.Characters[name]
	v, err := r.characterVoice(ctx, p.file(p.Paths.Original, c.Reference))
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(voicePrint{encoderSHA, files.referenceHash, v}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(p.file(p.Paths.Characters, c.Fingerprint), append(raw, '\n'))
}

func (p *profile) inspectVoices() {
	p.voices = make(map[string]characterFiles, len(p.Characters))
	p.Progress.Characters = make(map[string]string, len(p.Characters))
	for name := range p.Characters {
		p.inspectVoice(name)
	}
}

func (p *profile) inspectVoice(name string) {
	files := p.characterFiles(name, p.Characters[name])
	p.voices[name] = files
	state := "pending"
	if files.vector != nil {
		state = "ready"
	}
	if files.err != nil {
		state = "blocked"
	}
	p.Progress.Characters[name] = state
}

func (p *profile) allVoicesReady() bool {
	for _, s := range p.Progress.Characters {
		if s != "ready" {
			return false
		}
	}
	return true
}

// Проверяем обязательные образцы до длительного отбора и обучения остальных голосов.
func (p *profile) checkVoiceReference(name string) error {
	path := p.file(p.Paths.Original, p.Characters[name].Reference)
	st, err := os.Stat(path)
	if err == nil && (!st.Mode().IsRegular() || st.Size() == 0) {
		err = errors.New("нужен непустой звуковой файл")
	}
	if err == nil {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			return f.Close()
		}
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("образец голоса %s недоступен: %s (%w). Укажите существующую оригинальную запись этого персонажа в characters.%s.reference в spec.yaml", name, path, err, name)
}

func (p *profile) checkVoiceReferences(ctx context.Context) error {
	var failures []error
	for _, name := range slices.Sorted(maps.Keys(p.Characters)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := p.checkVoiceReference(name); err != nil {
			if p.Progress.Characters != nil {
				p.Progress.Characters[name] = "blocked"
			}
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (p *profile) prepareVoices(ctx context.Context) error {
	activity.Printf(ctx, "%s — подготовка голосов\n", p.Game)
	done := p.readyVoices()
	activity.Step(ctx, voiceStage, done, len(p.Characters), "")
	if done == len(p.Characters) {
		return ctx.Err()
	}
	var r recorder
	defer r.close()
	var failures []error
	for _, name := range slices.Sorted(maps.Keys(p.Characters)) {
		if err := nextUnit(ctx); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if p.voices[name].vector != nil {
			continue
		}
		activity.Step(ctx, voiceStage, done, len(p.Characters), name)
		activity.Printf(ctx, "  %s\n", name)
		r.releaseGrowingSessions(ctx)
		err := activity.CommandError(ctx, p.prepareCharacter(ctx, name, &r))
		if activity.Canceled(err) || errors.Is(err, errVRAM) || ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			return errors.Join(append(failures, err)...)
		}
		if err != nil {
			p.Progress.Characters[name] = "blocked"
			failures = append(failures, fmt.Errorf("персонаж %s: %w", name, err))
			activity.Action(ctx, name+" · "+err.Error())
		} else {
			p.Progress.Characters[name] = "ready"
			done++
		}
		if err := p.save(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		activity.Step(ctx, voiceStage, done, len(p.Characters), "")
	}
	if err := p.inspect(ctx); err != nil {
		return errors.Join(append(failures, err)...)
	}
	if !p.allVoicesReady() {
		for name := range p.Characters {
			if p.voices[name].vector == nil {
				p.Progress.Characters[name] = "blocked"
				if len(failures) == 0 {
					failures = append(failures, fmt.Errorf("не удалось подтвердить отпечаток %s", name))
				}
			}
		}
		if err := p.save(); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}
