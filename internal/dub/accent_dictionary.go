package dub

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

type accentLexicon struct {
	accents  map[string]uint8
	variants map[string][]string
}

func (v *accentLexicon) loadAccentDictionaries(ctx context.Context, dir string) error {
	v.variants = make(map[string][]string)
	v.accents = make(map[string]uint8)
	err := readAccentFile(ctx, filepath.Join(dir, "accents.json.gz"), func(word, form string) {
		if i, ok := accentPosition(word, form); ok {
			v.accents[word] = i
		}
	})
	if err != nil {
		return err
	}
	return readAccentFile(ctx, filepath.Join(dir, "omographs.json.gz"), func(word string, forms []string) {
		for _, form := range forms {
			if _, ok := accentPosition(word, form); !ok {
				continue
			}
			if !slices.Contains(v.variants[word], form) {
				v.variants[word] = append(v.variants[word], form)
			}
		}
	})
}

// Храним позицию в исходном слове. Словарь также содержит односложные слова и замены е/ё.
func accentPosition(word, form string) (uint8, bool) {
	before, after, ok := strings.Cut(form, "+")
	i := len(before)
	if !ok || i > 255 || len(form) != len(word)+1 || !strings.HasPrefix(word, before) || word[i:] != after {
		return 0, false
	}
	first, n := utf8.DecodeRuneInString(after)
	if !strings.ContainsRune(russianVowels, first) {
		return 0, false
	}
	return uint8(i), strings.ContainsAny(before, russianVowels) || strings.ContainsAny(after[n:], russianVowels)
}

// Потоковое чтение не требует распаковывать весь словарь в память.
func readAccentFile[T any](ctx context.Context, path string, add func(string, T)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer z.Close()
	d := json.NewDecoder(z)
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return fmt.Errorf("неверный формат словаря %s", path)
	}
	for d.More() {
		if err := ctx.Err(); err != nil {
			return err
		}
		key, err := d.Token()
		if err != nil {
			return err
		}
		var value T
		if err := d.Decode(&value); err != nil {
			return err
		}
		add(key.(string), value)
	}
	_, err = d.Token()
	return err
}
