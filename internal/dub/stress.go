package dub

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var textUnits = regexp.MustCompile(`\.\.\.|[\p{L}\p{M}\p{N}+]+(?:-[\p{L}\p{M}\p{N}+]+)*|\s+|.`)

type stressResolver func(context.Context, string, string, string, []string) (string, error)

// Внутренняя прописная гласная задаёт ударение вручную. Начальная
// прописная буква и аббревиатуры сохраняют своё обычное значение.
var manualStressWord = regexp.MustCompile(`^[А-ЯЁа-яё][а-яё]*([АЕЁИОУЫЭЮЯ])[а-яё]*$`)

func withCapitalStress(word string) string {
	m := manualStressWord.FindStringSubmatchIndex(word)
	if m == nil || word == strings.ToUpper(word) {
		return word
	}
	return word[:m[2]] + "+" + word[m[2]:]
}

// Границы предложения выбираются по исходному тексту, до вставки плюсов.
func (v *accentLexicon) markStress(ctx context.Context, text string, resolve stressResolver) (string, error) {
	text = acuteVowel.ReplaceAllString(text, "+$1")
	var out strings.Builder
	end := 0
	for _, span := range textUnits.FindAllStringIndex(text, -1) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		token := text[span[0]:span[1]]
		word := strings.ToLower(token)
		if strings.ContainsAny(word, "+ё") || withCapitalStress(token) != token {
			continue
		}
		var marked string
		if variants := v.variants[word]; len(variants) > 1 {
			before, after := text[:span[0]], text[span[1]:]
			if i := strings.LastIndexAny(before, ".!?…;"); i >= 0 {
				_, n := utf8.DecodeRuneInString(before[i:])
				before = before[i+n:]
			}
			if i := strings.IndexAny(after, ".!?…;"); i >= 0 {
				after = after[:i]
			}
			choice, err := resolve(ctx, before, word, after, variants)
			if err != nil {
				return "", err
			}
			if !slices.Contains(variants, choice) {
				return "", fmt.Errorf("RUAccent: неизвестное чтение %q для %q", choice, word)
			}
			marked = choice
		} else if i, ok := v.accents[word]; ok {
			marked = word[:i] + "+" + word[i:]
		}
		if marked == "" {
			continue
		}
		// Сохраняем исходный регистр и пунктуацию.
		i := span[0] + strings.IndexByte(marked, '+')
		out.WriteString(text[end:i])
		out.WriteByte('+')
		end = i
	}
	out.WriteString(text[end:])
	return out.String(), nil
}
