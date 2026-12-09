package dub

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"game-dubbing/internal/activity"
)

type archivePlan struct {
	packageSpec
	input string
	lines int
}

func (p *profile) selectPackage(has func(string) bool) packageSpec {
	selected := p.Package
	selected.Files = nil
	for _, f := range p.Package.Files {
		if f.Format == "wav" {
			if has(f.Line) {
				selected.Files = append(selected.Files, f)
			}
			continue
		}
		samples := make(map[string]string)
		for name, id := range f.Samples {
			if has(id) {
				samples[name] = id
			}
		}
		timelines := make(map[string]timelineSpec)
		for name, t := range f.Timelines {
			t = t.available(has)
			if len(t.Clips) > 0 {
				timelines[name] = t
			}
		}
		if len(samples)+len(timelines) > 0 {
			f.Samples, f.Timelines = samples, timelines
			selected.Files = append(selected.Files, f)
		}
	}
	return selected
}

// Для предварительной оценки в меню достаточно проверить наличие дублей.
func (p *profile) availablePackage() packageSpec {
	return p.selectPackage(func(id string) bool {
		info, err := os.Stat(p.file(p.Paths.Translate, id+".wav"))
		return err == nil && info.Mode().IsRegular() && info.Size() > 0
	})
}

func (p *profile) archivePlan(ctx context.Context, verified map[string]lineState) (archivePlan, error) {
	if p.Package.Tree != "" {
		plan, _, err := p.packTree(ctx, nil)
		return plan, err
	}
	inputs := make(map[string]string)
	for _, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return archivePlan{}, err
		}
		// inspectLine уже сверил этот WAV с сохранённой контрольной суммой.
		if state := verified[l.ID]; state.State == "ready" && state.Audio != "" {
			inputs[l.ID] = state.Audio
			continue
		}
		wav := p.file(p.Paths.Translate, l.ID+".wav")
		info, err := os.Stat(wav)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return archivePlan{}, err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return archivePlan{}, fmt.Errorf("ожидался непустой WAV: %s", wav)
		}
		hash, err := fileDigest(wav)
		if err != nil {
			return archivePlan{}, err
		}
		inputs[l.ID] = hash
	}
	selected := p.selectPackage(func(id string) bool { return inputs[id] != "" })
	if len(selected.Files) == 0 {
		return archivePlan{}, fmt.Errorf("нет готовых WAV для упаковки в %s", p.Paths.Translate)
	}
	bases := map[string]string{}
	for _, f := range selected.Files {
		for _, t := range f.Timelines {
			if _, ok := bases[t.Original]; ok {
				continue
			}
			h, err := fileDigest(p.file(p.Paths.Original, t.Original))
			if err != nil {
				return archivePlan{}, err
			}
			bases[t.Original] = h
		}
	}
	input := signature("dispatch-zip-v1", p.Package, inputs)
	if len(bases) > 0 {
		input = signature("dispatch-timeline-v1", p.Package, inputs, bases)
	}
	return archivePlan{selected, input, len(inputs)}, nil
}

func (plan archivePlan) status(total int) string {
	if plan.lines < total {
		return "partial"
	}
	return "ready"
}

func (s progress) archiveCurrent() bool {
	return s.Archive == "ready" || s.Archive == "partial"
}

func (p *profile) steamPath(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	if filepath.IsAbs(p.SteamDir) {
		return p.SteamDir, nil
	}
	if !localPath(p.SteamDir) {
		return "", fmt.Errorf("укажите каталог игры в steam_dir или --steam-dir")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local/share/Steam/steamapps/common", p.SteamDir), nil
}

func bankCachePath(hash string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cache", "dispatch-dub", "banks", hash+".bank"), nil
}

func (p *profile) originalBank(steam string, f packedFile) ([]byte, error) {
	cache, err := bankCachePath(f.SourceHash)
	if err != nil {
		return nil, err
	}
	steam, err = p.steamPath(steam)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(cache)
	if err == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == f.SourceHash {
		return data, nil
	}
	data, err = os.ReadFile(filepath.Join(steam, f.Target))
	if err != nil {
		return nil, err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != f.SourceHash {
		return nil, fmt.Errorf("%s: ожидается исходный банк %s, найден %s", f.Target, f.SourceHash, got)
	}
	if err = atomicWrite(cache, data); err != nil {
		return nil, err
	}
	return data, nil
}

func (s packageSpec) workUnits() int {
	if s.Tree != "" {
		return 1
	}
	total := len(s.Files)
	for _, file := range s.Files {
		total += len(file.Samples) + len(file.Timelines)
	}
	return total
}

func (p *profile) packedData(ctx context.Context, steam string, f packedFile, track func(int, string)) ([]byte, error) {
	if f.Format == "wav" {
		return os.ReadFile(p.file(p.Paths.Translate, f.Line+".wav"))
	}
	original, err := p.originalBank(steam, f)
	if err != nil {
		return nil, err
	}
	voices := map[string]encodedVoice{}
	for sample, id := range f.Samples {
		track(len(voices), f.Target)
		activity.Action(ctx, "Кодирование дорожки "+id)
		ref, err := probe(ctx, p.file(p.Paths.Original, id+".wav"))
		if err != nil {
			return nil, err
		}
		v, err := encodeVorbis(ctx, p.file(p.Paths.Translate, id+".wav"), f.Quality, ref.Channels)
		if err != nil {
			return nil, err
		}
		voices[sample] = v
	}
	if len(f.Timelines) > 0 {
		dir, err := os.MkdirTemp("", "dispatch-timeline-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		for sample, t := range f.Timelines {
			track(len(voices), f.Target)
			activity.Action(ctx, "Сведение дорожки "+sample)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			v, err := p.encodeTimeline(ctx, t, filepath.Join(dir, "scene.wav"), f.Quality)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", sample, err)
			}
			voices[sample] = v
		}
	}
	track(len(voices), f.Target)
	activity.Action(ctx, "Запись банка в архив")
	return replaceBank(original, voices)
}

func (p *profile) pack(ctx context.Context, steam string) error {
	output := p.file(p.Paths.Dist, p.Package.Archive)
	plan := archivePlan{packageSpec: p.Package}
	if plan.Tree == "" || p.Progress.archiveCurrent() {
		var err error
		plan, err = p.archivePlan(ctx, nil)
		if err != nil {
			return err
		}
	}
	total := plan.workUnits()
	if plan.Tree == "" {
		activity.Printf(ctx, "Реплик для упаковки · %d из %d\n", plan.lines, len(p.Lines))
	}
	if p.Progress.archiveCurrent() && p.Progress.ArchiveInput == plan.input {
		activity.Step(ctx, packStage, total, total, "")
		activity.Printf(ctx, "Архив готов: %s\n", output)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(output), ".package-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	z := zip.NewWriter(tmp)
	if plan.Tree != "" {
		plan, total, err = p.packTree(ctx, z)
	} else {
		err = p.packFiles(ctx, z, steam, plan.packageSpec)
	}
	if err != nil {
		return err
	}
	activity.Action(ctx, "Завершение записи ZIP")
	if err = z.Close(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	hash, err := fileDigest(tmp.Name())
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), output); err != nil {
		return err
	}
	p.Progress.ArchiveInput = plan.input
	p.Progress.ArchiveHash = hash
	p.Progress.Archive = plan.status(len(p.Lines))
	activity.Step(ctx, packStage, total, total, "")
	if p.Progress.Archive == "partial" {
		activity.Printf(ctx, "Собран частичный архив · %d из %d реплик · %s\n", plan.lines, len(p.Lines), output)
	} else {
		activity.Printf(ctx, "Собран архив: %s\n", output)
	}
	return nil
}

func (p *profile) packFiles(ctx context.Context, z *zip.Writer, steam string, selected packageSpec) error {
	total := selected.workUnits()
	done := 0
	track := func(parts int, item string) { activity.Step(ctx, packStage, done+parts, total, item) }
	for _, f := range selected.Files {
		track(0, f.Target)
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := p.packedData(ctx, steam, f, track)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Target, err)
		}
		h := &zip.FileHeader{Name: f.Target, Method: zip.Deflate}
		h.SetMode(0644)
		w, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		for len(data) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := min(len(data), 1<<20)
			if _, err = w.Write(data[:chunk]); err != nil {
				return err
			}
			data = data[chunk:]
		}
		done += 1 + len(f.Samples) + len(f.Timelines)
		if done < total {
			track(0, "")
		}
	}
	return nil
}
