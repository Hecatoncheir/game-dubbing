package dub

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

func (p *profile) archiveInput() string {
	inputs := map[string]string{}
	for id, l := range p.Progress.Lines {
		inputs[id] = l.Audio
	}
	return signature("dispatch-zip-v1", p.Package, inputs)
}

func (p *profile) originalBank(steam string, f packedFile) ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if steam == "" {
		steam = p.SteamDir
		if !filepath.IsAbs(steam) {
			if !localPath(steam) {
				return nil, fmt.Errorf("укажите каталог игры в steam_dir или --steam-dir")
			}
			steam = filepath.Join(home, ".local/share/Steam/steamapps/common", steam)
		}
	}
	cache := filepath.Join(home, ".cache", "dispatch-dub", "banks", f.SourceHash+".bank")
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

func (p *profile) packedData(ctx context.Context, steam string, f packedFile) ([]byte, error) {
	if f.Format == "wav" {
		return os.ReadFile(p.file(p.Paths.Translate, f.Line+".wav"))
	}
	original, err := p.originalBank(steam, f)
	if err != nil {
		return nil, err
	}
	voices := map[string]encodedVoice{}
	for sample, id := range f.Samples {
		v, err := encodeVorbis(ctx, p.file(p.Paths.Translate, id+".wav"), f.Quality)
		if err != nil {
			return nil, err
		}
		voices[sample] = v
	}
	return replaceBank(original, voices)
}

func (p *profile) pack(ctx context.Context, steam string) error {
	output := p.file(p.Paths.Dist, p.Package.Archive)
	if p.Progress.Archive == "ready" {
		fmt.Println("Архив готов:", output)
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
	for _, f := range p.Package.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := p.packedData(ctx, steam, f)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Target, err)
		}
		h := &zip.FileHeader{Name: f.Target, Method: zip.Deflate}
		h.SetMode(0644)
		w, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err = w.Write(data); err != nil {
			return err
		}
	}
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
	if err = os.Rename(tmp.Name(), output); err != nil {
		return err
	}
	p.Progress.ArchiveInput = p.archiveInput()
	p.Progress.ArchiveHash = hash
	p.Progress.Archive = "ready"
	fmt.Println("Собран архив:", output)
	return nil
}
