package dub

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const latinWordPattern = `[\p{Latin}][\p{Latin}\p{M}]*(?:[-'’][\p{Latin}][\p{Latin}\p{M}]*)*`

var latinWord = regexp.MustCompile("^" + latinWordPattern + "$")
var latinName = regexp.MustCompile("^" + latinWordPattern + "(?:[ \\t\\x{a0}\\x{202f}]+" + latinWordPattern + ")*$")

// Обратные кавычки вокруг слов в ответе модели обозначают оформление текста.
var inlineSpeech = regexp.MustCompile("`([^`\\r\\n]+)`")

func cleanSpeechMarkup(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") && strings.HasSuffix(s, "```") && len(s) >= 6 {
		s = strings.TrimSpace(s[3 : len(s)-3])
		if body, ok := strings.CutPrefix(s, "text\n"); ok {
			s = strings.TrimSpace(body)
		}
	}
	return inlineSpeech.ReplaceAllString(s, "$1")
}

func plausibleNameReading(name, reading string) bool {
	// У составного названия проверяем, что модель не потеряла второе слово.
	parts := strings.FieldsFunc(reading, func(r rune) bool { return r == '-' || unicode.IsSpace(r) })
	return len(parts) >= len(strings.Fields(name)) && len(parts) <= len([]rune(name))
}

// При трёх отклонённых ответах модели даём Vosk проверяемое приближённое
// чтение по написанию. Числа и смешанные обозначения обрабатываются отдельно.
var latinSounds = strings.NewReplacer(
	"shch", "щ", "sch", "ш", "sh", "ш", "ch", "ч", "ph", "ф", "th", "т", "kh", "х",
	"zh", "ж", "ck", "к", "qu", "кв", "ee", "и", "oo", "у", "yu", "ю", "ya", "я",
	"a", "а", "b", "б", "c", "к", "d", "д", "e", "е", "f", "ф", "g", "г", "h", "х",
	"i", "и", "j", "дж", "k", "к", "l", "л", "m", "м", "n", "н", "o", "о", "p", "п",
	"q", "к", "r", "р", "s", "с", "t", "т", "u", "у", "v", "в", "w", "у", "x", "кс",
	"y", "й", "z", "з", "æ", "э", "œ", "ё", "ß", "с", "ł", "л", "'", "", "’", "",
)
var latinLetterNames = strings.Fields("эй би си ди и эф джи эйч ай джей кей эл эм эн оу пи кью ар эс ти ю ви дабл-ю экс уай зед")

func transliterateName(s string) string {
	words := strings.Fields(s)
	for i, word := range words {
		letters := strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Mn, r) {
				return -1
			}
			return r
		}, norm.NFD.String(word))
		if len(letters) <= 5 && strings.Trim(letters, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
			var names []string
			for _, r := range letters {
				names = append(names, latinLetterNames[r-'A'])
			}
			words[i] = strings.Join(names, "-")
		} else {
			words[i] = latinSounds.Replace(strings.ToLower(letters))
		}
		source := []rune(word)
		spoken := []rune(words[i])
		if len(spoken) > 0 && unicode.IsUpper(source[0]) {
			spoken[0] = unicode.ToUpper(spoken[0])
			words[i] = string(spoken)
		}
	}
	reading := strings.Join(words, " ")
	if !russianReading.MatchString(reading) {
		return ""
	}
	return reading
}
