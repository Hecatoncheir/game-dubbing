package dub

import (
	"archive/zip"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/poe2"
)

func (p *profile) checkPoE2Source(steam string, f packedFile) error {
	dir, err := p.steamPath(steam)
	if err != nil {
		return err
	}
	hash, err := fileDigest(filepath.Join(dir, poe2.IndexPath))
	if err != nil {
		return err
	}
	if hash != f.SourceHash {
		return fmt.Errorf("индекс Bundles2 отличается от исходного, проверьте версию игры и подготовьте новый профиль")
	}
	return nil
}

func (p *profile) encodePoE2(ctx context.Context, id string, quality int) ([]byte, error) {
	ref, err := readWave(p.file(p.Paths.Original, id+".wav"))
	if err != nil {
		return nil, err
	}
	data, err := oggVorbis(ctx, p.file(p.Paths.Translate, id+".wav"), quality, ref.channels)
	if err != nil {
		return nil, err
	}
	v, err := readOgg(data)
	if err != nil {
		return nil, err
	}
	if v.frames != uint64(ref.frames()) || v.rate != ref.rate || v.channels != ref.channels {
		return nil, fmt.Errorf("длина, частота или каналы отличаются от оригинала")
	}
	return data, nil
}

func (p *profile) packPoE2(ctx context.Context, z *zip.Writer, steam string, f packedFile) error {
	game, err := p.steamPath(steam)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "poe2-pack-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	index, err := poe2.Open(ctx, game, tmp)
	if err != nil {
		return err
	}
	if index.Hash != f.SourceHash {
		return fmt.Errorf("индекс Bundles2 изменился во время упаковки")
	}
	paths := slices.Sorted(maps.Keys(f.Samples))
	sizes := make([]int, len(paths))
	var voices []byte
	for i, virtual := range paths {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		id := f.Samples[virtual]
		activity.Step(ctx, packStage, i, len(paths)+1, id)
		data, err := p.encodePoE2(ctx, id, f.Quality)
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if len(data) > (512<<20)-len(voices) {
			return fmt.Errorf("дубли превышают 512 МиБ")
		}
		sizes[i] = len(data)
		voices = append(voices, data...)
	}
	activity.Step(ctx, packStage, len(paths), len(paths)+1, poe2.IndexPath)
	changed, err := index.Redirect(paths, sizes)
	if err != nil {
		return err
	}
	for _, entry := range []struct {
		name string
		data []byte
	}{{poe2.VoicePath, voices}, {poe2.IndexPath, changed}} {
		if err := ctx.Err(); err != nil {
			return err
		}
		dst, err := z.Create(entry.name)
		if err != nil {
			return err
		}
		if err = poe2.WriteBundle(dst, entry.data, entry.name == poe2.IndexPath); err != nil {
			return err
		}
	}
	return nil
}
