package dub

import (
	"bytes"
	"context"
	"fmt"
	"os"
)

// Перенос выполняется под блокировкой профиля. При прерывании после
// копирования повторный проход проверит обе копии перед удалением старой.
func (p *profile) migrateSpoken(id string) error {
	old := p.file(p.Paths.Translate, id+".txt")
	data, err := os.ReadFile(old)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	path := p.file(".game-dubbing/legacy-spoken", id+".txt")
	current, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err):
		if err := atomicWrite(path, data); err != nil {
			return err
		}
	case err != nil:
		return err
	case !bytes.Equal(current, data):
		return fmt.Errorf("различаются тексты %s и %s. Сохраните нужный вариант перед переносом", old, path)
	}
	if err == nil {
		a, e := os.Stat(old)
		if e != nil {
			return e
		}
		b, e := os.Stat(path)
		if e != nil {
			return e
		}
		if os.SameFile(a, b) {
			return fmt.Errorf("старый и новый пути указывают на один файл: %s и %s", old, path)
		}
	}
	return os.Remove(old)
}

func (p *profile) migrateSpokenTexts(ctx context.Context) error {
	for _, line := range p.Lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := p.migrateSpoken(line.ID); err != nil {
			return err
		}
	}
	return nil
}
