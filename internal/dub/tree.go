package dub

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
)

type treeEntry struct {
	Name string
	Mode os.FileMode
}

func (p *profile) treeEntries(ctx context.Context) ([]treeEntry, error) {
	root := p.file(p.Package.Tree, "")
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	profileRoot, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(resolved) != filepath.Join(profileRoot, p.Package.Tree) {
		return nil, fmt.Errorf("символьная ссылка в пути package.tree: %s", root)
	}
	dist, err := filepath.EvalSymlinks(p.file(p.Paths.Dist, ""))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		rel, err := filepath.Rel(resolved, dist)
		if err != nil {
			return nil, err
		}
		if filepath.IsLocal(rel) {
			return nil, fmt.Errorf("каталог dist находится внутри package.tree: %s", dist)
		}
	}
	var entries []treeEntry
	seen := map[string]bool{}
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == root {
			if !d.IsDir() {
				return fmt.Errorf("ожидался каталог %s", root)
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		key := strings.ToLower(name)
		if !localPath(name) || seen[key] {
			return fmt.Errorf("недопустимый или повторный путь в ZIP: %s", name)
		}
		seen[key] = true
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			name += "/"
		case info.Mode().IsRegular():
			files++
		default:
			return fmt.Errorf("в каталоге установки ожидается обычный файл: %s", path)
		}
		entries = append(entries, treeEntry{name, info.Mode()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if files == 0 {
		return nil, fmt.Errorf("нет файлов для упаковки в %s", root)
	}
	return entries, nil
}

// Проверка и упаковка вычисляют подпись одних и тех же путей и байтов.
func (p *profile) packTree(ctx context.Context, z *zip.Writer) (archivePlan, int, error) {
	entries, err := p.treeEntries(ctx)
	if err != nil {
		return archivePlan{}, 0, err
	}
	hashes := make([]string, 0, len(entries))
	buf := make([]byte, 128<<10)
	for i, entry := range entries {
		if err := ctx.Err(); err != nil {
			return archivePlan{}, 0, err
		}
		h := sha256.New()
		var dst io.Writer = h
		if z != nil {
			activity.Step(ctx, packStage, i, len(entries), entry.Name)
			header := zip.FileHeader{Name: entry.Name, Method: zip.Deflate}
			header.SetMode(entry.Mode.Perm() | (entry.Mode & os.ModeDir))
			w, err := z.CreateHeader(&header)
			if err != nil {
				return archivePlan{}, 0, err
			}
			dst = io.MultiWriter(w, h)
		}
		if entry.Mode.IsDir() {
			continue
		}
		if err = copyTreeFile(ctx, p.file(p.Package.Tree, entry.Name), dst, buf); err != nil {
			return archivePlan{}, 0, err
		}
		hashes = append(hashes, fmt.Sprintf("%x", h.Sum(nil)))
	}
	plan := archivePlan{packageSpec: p.Package, input: signature("tree-v1", p.Package, entries, hashes), lines: len(p.Lines)}
	if p.Package.Tree == p.Paths.Translate {
		names := make(map[string]bool, len(entries))
		for _, entry := range entries {
			names[entry.Name] = true
		}
		plan.lines = 0
		for _, l := range p.Lines {
			if names[l.ID+".wav"] {
				plan.lines++
			}
		}
	}
	return plan, len(entries), nil
}

func copyTreeFile(ctx context.Context, path string, w io.Writer, buf []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := f.Read(buf)
		if n > 0 {
			if _, e := w.Write(buf[:n]); e != nil {
				return e
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
