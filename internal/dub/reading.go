package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"game-dubbing/internal/activity"
)

// Держим число вместе с дробной частью, единицей измерения или знаком процента.
const digitSpace = `[ \x{00a0}\x{202f}]`
const numberPart = `[+−-]?(?:[$₽€]` + digitSpace + `?)?[0-9]+(?:` + digitSpace + `[0-9]{3})*(?:[.,:/–-][0-9]+)*(?:` + digitSpace + `?[%₽€$°]|-?[\p{L}\p{M}]+)?`
const wordPart = `[\p{L}\p{M}\p{N}+]+(?:[-’'][\p{L}\p{M}\p{N}+]+)*`

var readingParts = regexp.MustCompile(numberPart + "|" + wordPart + `|[^\s\p{Z}]`)
var russianReading = regexp.MustCompile(`^[А-Яа-яЁё]+([ -][А-Яа-яЁё]+)*$`)
var contextWords = regexp.MustCompile(`[\p{L}\p{N}]+`)

func (v *voskText) readingFor(text string) string {
	if v != nil {
		if reading, ok := v.readings[text]; ok {
			return reading
		}
	}
	return text
}

func (v *voskText) unreadableParts(text string) [][]int {
	var parts [][]int
	tokens := readingParts.FindAllStringIndex(text, -1)
	for i := 0; i < len(tokens); i++ {
		span := tokens[i]
		if latinWord.MatchString(text[span[0]:span[1]]) {
			// Имена из нескольких слов передаём целиком, сохраняя границы пунктуации.
			for i+1 < len(tokens) {
				next := tokens[i+1]
				gap := text[span[1]:next[0]]
				if gap == "" || strings.Trim(gap, " \t\u00a0\u202f") != "" || !latinWord.MatchString(text[next[0]:next[1]]) {
					break
				}
				span[1] = next[1]
				i++
			}
		}
		// Внутри реплики Vosk принимает и отдельные знаки пунктуации.
		if _, err := v.encode("а " + text[span[0]:span[1]]); err != nil {
			parts = append(parts, span)
		}
	}
	return parts
}

// Развёрнутые в слова соседние обозначения произносятся раздельно.
func appendSpeechPart(b *strings.Builder, part string) {
	if part == "" {
		return
	}
	last, _ := utf8.DecodeLastRuneInString(b.String())
	first, _ := utf8.DecodeRuneInString(part)
	if unicode.IsLetter(last) && unicode.IsLetter(first) {
		b.WriteByte(' ')
	}
	b.WriteString(part)
}

func (v *voskText) encodeForSpeech(ctx context.Context, text string) (voskSequence, error) {
	if reading, ok := v.readings[text]; ok {
		return v.encode(reading)
	}
	seq, err := v.encode(text)
	if err == nil {
		return seq, nil
	}
	var result strings.Builder
	last := 0
	for _, span := range v.unreadableParts(text) {
		start, end := span[0], span[1]
		reading, e := v.askReading(ctx, text, start, end)
		if e != nil {
			return voskSequence{}, e
		}
		appendSpeechPart(&result, text[last:start])
		appendSpeechPart(&result, reading)
		last = end
	}
	if last == 0 {
		return seq, err
	}
	appendSpeechPart(&result, text[last:])
	spoken := result.String()
	seq, err = v.encode(spoken)
	if err == nil {
		if v.readings == nil {
			v.readings = make(map[string]string)
		}
		v.readings[text] = spoken
	}
	return seq, err
}

// Некоторые ответы повторяют целую реплику, развернув в ней выделенное число.
func echoesContext(reading, before, after string) bool {
	words := func(text string) string {
		return strings.Join(contextWords.FindAllString(strings.ToLower(text), -1), " ")
	}
	left, right, spoken := words(before), words(after), words(reading)
	return (left != "" || right != "") &&
		(left == "" || strings.HasPrefix(spoken, left+" ")) &&
		(right == "" || strings.HasSuffix(spoken, " "+right))
}

func (v *voskText) askReading(ctx context.Context, text string, start, end int) (string, error) {
	const generalInstruction = "Ты готовишь произношение для русского синтезатора речи. В поле reading запиши только то, как вслух читается фрагмент между ⟦ и ⟧. Окружающие слова даны для выбора падежа и значения. Сохрани значение и единицы числа. Иностранные имена передай по звучанию. Используй русские буквы, пробелы и дефисы. Не переводи и не дополняй реплику."
	part := text[start:end]
	contextLine := text[:start] + "⟦" + part + "⟧" + text[end:]
	instruction, prompt := generalInstruction, contextLine
	name := latinName.MatchString(part)
	if name {
		instruction = "Передай иностранное название русскими буквами так, как оно звучит. В поле reading запиши только само название. Например, Silent Hill звучит как Сайлент Хилл. Сохрани все части названия в исходном порядке. Без латиницы, пояснений и перевода значения."
		prompt = "Название: " + part + "\nРеплика: " + contextLine
	}
	initial := prompt
	activity.Printf(ctx, "GigaChat подбирает произношение «%s»\n", part)
	for attempt := 0; attempt < 3; attempt++ {
		content, err := requestChatField(ctx, "reading", instruction, prompt, 42+attempt)
		if err != nil {
			return "", fmt.Errorf("произношение %q через локальный GigaChat: %w", part, err)
		}
		if reading := v.parseReading(content, text[:start], part, text[end:]); reading != "" {
			activity.Printf(ctx, "Произношение «%s» → «%s»\n", part, reading)
			return reading, nil
		}
		prompt = initial + "\nПредыдущий ответ отклонён. Запиши только выделенный фрагмент русскими словами."
	}
	if name {
		reading := transliterateName(part)
		if _, err := v.encode(reading); err == nil {
			activity.Printf(ctx, "Запасное чтение названия «%s» → «%s»\n", part, reading)
			return reading, nil
		}
	}
	return "", fmt.Errorf("%w: GigaChat не дал читаемого варианта для %q за 3 попытки", errPronunciation, part)
}

func (v *voskText) parseReading(content, before, part, after string) string {
	var reply struct{ Reading string }
	if json.Unmarshal([]byte(content), &reply) != nil {
		return ""
	}
	reading := strings.Trim(cleanSpeechMarkup(reply.Reading), "«»\"")
	if !russianReading.MatchString(reading) || echoesContext(reading, before, after) {
		return ""
	}
	if latinName.MatchString(part) && !plausibleNameReading(part, reading) {
		return ""
	}
	if _, err := v.encode(reading); err != nil {
		return ""
	}
	return reading
}
