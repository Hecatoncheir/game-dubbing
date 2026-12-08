package dub

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

const legacyLoRA = ".game-dubbing/lora"

var adapterFilename = regexp.MustCompile(`^[0-9a-f]{64}\.gguf$`)

func (p *profile) hasLegacyFingerprint(name string, c character) bool {
	if c.Fingerprint != filepath.Join(name, "fingerprint.json") {
		return false
	}
	for _, other := range p.Characters {
		if other.Fingerprint == name+".json" {
			return false
		}
	}
	return true
}

// Вызывается под блокировкой профиля. При повторном запуске преимущество
// у файлов в новом каталоге. Чужие файлы и незавершённое обучение не трогаем.
func (p *profile) migrateCharacterFiles() error {
	for name, c := range p.Characters {
		if p.hasLegacyFingerprint(name, c) {
			old := p.file(p.Paths.Characters, name+".json")
			if err := moveFileIfMissing(old, p.file(p.Paths.Characters, c.Fingerprint)); err != nil {
				return err
			}
		}
		old := p.file(legacyLoRA, name)
		entries, err := os.ReadDir(old)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		dir := p.file(p.Paths.Characters, name)
		for _, entry := range entries {
			if adapterFilename.MatchString(entry.Name()) {
				if err := moveFileIfMissing(filepath.Join(old, entry.Name()), filepath.Join(dir, entry.Name())); err != nil {
					return err
				}
			}
		}
		// Только после весов публикуем сведения о готовом адаптере.
		if err := moveFileIfMissing(filepath.Join(old, "state.json"), filepath.Join(dir, "state.json")); err != nil {
			return err
		}
		if err := removeEmptyDir(old); err != nil {
			return err
		}
	}
	return removeEmptyDir(p.file(legacyLoRA, ""))
}

func removeEmptyDir(dir string) error {
	err := syscall.Rmdir(dir)
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	return err
}

func moveFileIfMissing(old, dest string) error {
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return err
	}
	info, err := os.Lstat(old)
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	err = os.Rename(old, dest)
	if os.IsNotExist(err) {
		// В общем кеше тот же файл мог одновременно перенести другой процесс.
		if _, moved := os.Lstat(dest); moved == nil {
			return nil
		}
	}
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	data, err := os.ReadFile(old)
	if err != nil {
		return err
	}
	if err := atomicWrite(dest, data); err != nil {
		return err
	}
	return os.Remove(old)
}
