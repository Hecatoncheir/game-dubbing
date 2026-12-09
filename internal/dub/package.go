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

func (p *profile) archiveInput(ctx context.Context) string {
	if p.Package.Tree != "" {
		hash, _, _ := p.packTree(ctx, nil)
		return hash
	}
	inputs := map[string]string{}
	for id, l := range p.Progress.Lines {
		inputs[id] = l.Audio
	}
	bases := map[string]string{}
	for _, f := range p.Package.Files {
		for _, t := range f.Timelines {
			if _, ok := bases[t.Original]; ok {
				continue
			}
			h, err := fileDigest(p.file(p.Paths.Original, t.Original))
			if err != nil {
				return ""
			}
			bases[t.Original] = h
		}
	}
	if len(bases) > 0 {
		return signature("dispatch-timeline-v1", p.Package, inputs, bases)
	}
	return signature("dispatch-zip-v1", p.Package, inputs)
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
	total := p.Package.workUnits()
	if p.Progress.Archive == "ready" {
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
	var input string
	if p.Package.Tree != "" {
		input, total, err = p.packTree(ctx, z)
	} else {
		err = p.packFiles(ctx, z, steam, total)
		if err == nil {
			input = p.archiveInput(ctx)
		}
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
	p.Progress.ArchiveInput = input
	p.Progress.ArchiveHash = hash
	p.Progress.Archive = "ready"
	activity.Step(ctx, packStage, total, total, "")
	activity.Printf(ctx, "Собран архив: %s\n", output)
	return nil
}

func (p *profile) packFiles(ctx context.Context, z *zip.Writer, steam string, total int) error {
	done := 0
	track := func(parts int, item string) { activity.Step(ctx, packStage, done+parts, total, item) }
	for _, f := range p.Package.Files {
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
