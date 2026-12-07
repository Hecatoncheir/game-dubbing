package dub

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var subtitleDirection = regexp.MustCompile(`\([^()]*\)|\[[^\[\]]*\]|\{[^{}]*\}`)
var punctuationRun = regexp.MustCompile(`[.,!?:;…]+`)

// Проверяем оформление предложения перед пробным синтезом. Законные сочетания
// вроде «?!», многоточия и вложенные кавычки встречаются в игровых текстах.
func brokenPunctuation(s string) bool {
	var closing []rune
	for _, r := range s {
		if len(closing) > 0 && closing[len(closing)-1] == r {
			closing = closing[:len(closing)-1]
			continue
		}
		switch r {
		case '«':
			closing = append(closing, '»')
		case '„':
			closing = append(closing, '“')
		case '“':
			closing = append(closing, '”')
		case '"':
			closing = append(closing, '"')
		case '»', '”':
			return true
		}
	}
	line := strings.TrimRight(s, "»”\" ")
	if len(closing) > 0 || strings.HasSuffix(line, ",") || strings.HasSuffix(line, ";") || strings.HasSuffix(line, ":") {
		return true
	}
	for _, run := range punctuationRun.FindAllString(s, -1) {
		switch run {
		case ".", ",", "!", "?", ":", ";", "…", "...", "?!", "!?", "!!", "!!!", "??", "???", "!..", "?..", "!…", "?…":
		default:
			return true
		}
	}
	return false
}

func punctuation(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) {
			return r
		}
		return -1
	}, s)
}

func hasNegation(words []string) bool {
	for _, w := range words {
		switch w {
		case "не", "ни", "нет", "нельзя", "никто", "ничто", "ничего", "никогда", "никуда", "нигде", "никому":
			return true
		}
	}
	return false
}

func adaptationProblem(source, text string) string {
	if text == "" || strings.ContainsAny(text, "()[]{}`\n\r") || strings.IndexFunc(text, func(r rune) bool { return unicode.In(r, unicode.Cyrillic) }) < 0 {
		return "нет отдельной произносимой реплики"
	}
	if brokenPunctuation(text) {
		return "лишние знаки препинания"
	}
	for _, r := range withoutStress(text) {
		if (unicode.IsSymbol(r) || unicode.IsPunct(r)) && !strings.ContainsRune(".,!?:;…«»„“”\"'’-–—", r) && !strings.ContainsRune(source, r) {
			return "посторонний знак в тексте"
		}
	}
	a, b := transcriptWords(withoutStress(source)), transcriptWords(withoutStress(text))
	if slices.Equal(a, b) && punctuation(source) != punctuation(text) {
		return "модель изменила только пунктуацию"
	}
	if addsNumber(source, text) {
		return "появилось постороннее число"
	}
	if hasNegation(a) != hasNegation(b) {
		return "изменилось отрицание"
	}
	if len(a) > 1 && len(b) == 1 && slices.Contains(a, b[0]) {
		// В «Я готов» и «Давай же» пропуск одного слова может быть допустим.
		// Такие варианты всё равно проходят проверку смысла.
		if len(a) == 2 && (a[0] == "я" && b[0] == a[1] || a[1] == "же" && b[0] == a[0]) {
			return ""
		}
		return "от исходной фразы осталось одно слово"
	}
	return ""
}
