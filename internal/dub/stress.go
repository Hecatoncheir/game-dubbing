package dub

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Возвращает написание с + перед ударной гласной для словарной транскрипции.
// Варианты с неполным соответствием слогов или несколькими ударениями не угадываем.
func markedStress(word, phones string) string {
	syllables, stress := 0, 0
	for _, ph := range strings.Fields(phones) {
		if strings.HasSuffix(ph, "0") || strings.HasSuffix(ph, "1") {
			syllables++
			if strings.HasSuffix(ph, "1") {
				if stress != 0 {
					return ""
				}
				stress = syllables
			}
		}
	}
	count, position := 0, -1
	for pos, r := range word {
		if vowels[r] != "" {
			count++
			if count == stress {
				position = pos
			}
		}
	}
	if position < 0 || count != syllables || count < 2 {
		return ""
	}
	return word[:position] + "+" + word[position:]
}

func (v *voskText) addPronunciation(word string, next pronunciation) {
	old, exists := v.dictionary[word]
	if !exists || next.prob > old.prob {
		v.dictionary[word] = next
	}
	if !exists || old.phones == next.phones {
		return
	}
	a, b := markedStress(word, old.phones), markedStress(word, next.phones)
	if a == "" || b == "" {
		return
	}
	options := v.variants[word]
	if options == nil {
		if a == b {
			return
		}
		options = map[string]pronunciation{a: old}
		v.variants[word] = options
	}
	if current, ok := options[b]; !ok || next.prob > current.prob {
		options[b] = next
	}
}

type stressResolver func(context.Context, string, string, string, map[string]pronunciation) (string, error)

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
func (v *voskText) markStress(ctx context.Context, text string, resolve stressResolver) (string, error) {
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
			if _, ok := variants[choice]; !ok {
				return "", fmt.Errorf("RUAccent: неизвестное чтение %q для %q", choice, word)
			}
			marked = choice
		} else if i, ok := v.accents[word]; ok {
			marked = word[:i] + "+" + word[i:]
		} else {
			marked = markedStress(word, v.dictionary[word].phones)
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
