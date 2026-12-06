package dub

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func loadSpeechText(ctx context.Context, root string) (*voskText, error) {
	v, err := loadVoskText(filepath.Join(root, voskModelDir))
	if err != nil {
		return nil, err
	}
	return v, v.loadAccentDictionaries(ctx, filepath.Join(root, "ruaccent"))
}

func (v *voskText) loadAccentDictionaries(ctx context.Context, dir string) error {
	v.accents = make(map[string]uint8)
	err := readAccentFile(ctx, filepath.Join(dir, "accents.json.gz"), func(word, form string) {
		if i, ok := accentPosition(word, form); ok && markedStress(word, v.dictionary[word].phones) != form {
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
			if v.variants[word] == nil {
				v.variants[word] = make(map[string]pronunciation)
			}
			if _, exists := v.variants[word][form]; !exists {
				v.variants[word][form] = pronunciation{}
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
	if vowels[first] == "" {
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
