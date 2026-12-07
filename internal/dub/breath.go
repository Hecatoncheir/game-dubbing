package dub

import (
	"regexp"
	"strings"
)

var sighDirection = regexp.MustCompile(`^(?:(?:тяжко|тяжело|устало|глубоко|облегч[её]нно) )?(?:вздыхает|вздох|вздохнул[аи]?)(?: с облегчением)?$|^sighs?$`)
var breathDirection = regexp.MustCompile(`^(?:(?:глубоко|шумно|резко) )?(?:вдох|выдох|вдыхает|выдыхает)$|^breath(?:es? (?:in|out))?$`)

func cosyBreathTag(direction string) string {
	cue := strings.Trim(strings.ToLower(direction), "()[]{} .!…\t\n\r")
	switch {
	case sighDirection.MatchString(cue):
		return "[sigh]"
	case breathDirection.MatchString(cue):
		return "[breath]"
	default:
		return ""
	}
}

// Начало и конец сохраняются при перефразировании. В середине нужна
// однозначная граница между словами, сохранившимися в русском дубле.
func breathPosition(text string, words [][]int, before, after string) int {
	left := transcriptWords(subtitleDirection.ReplaceAllString(before, " "))
	right := transcriptWords(subtitleDirection.ReplaceAllString(after, " "))
	if len(left) == 0 {
		return 0
	}
	if len(right) == 0 {
		return len(text)
	}
	position := -1
	for i := 1; i < len(words); i++ {
		prev, next := words[i-1], words[i]
		if !strings.EqualFold(text[prev[0]:prev[1]], left[len(left)-1]) || !strings.EqualFold(text[next[0]:next[1]], right[0]) {
			continue
		}
		if position >= 0 {
			return -1
		}
		position = next[0]
	}
	return position
}

func cosyBreathing(text, subtitle string) string {
	if !strings.ContainsAny(text, "([{") && !strings.ContainsAny(subtitle, "([{") {
		return text
	}
	// Ремарки в явно заданном тексте имеют приоритет над субтитром.
	direct := false
	text = subtitleDirection.ReplaceAllStringFunc(text, func(direction string) string {
		if tag := cosyBreathTag(direction); tag != "" {
			direct = true
			return tag
		}
		return direction
	})
	if direct {
		return text
	}
	words := contextWords.FindAllStringIndex(text, -1)
	var out strings.Builder
	last := 0
	for _, span := range subtitleDirection.FindAllStringIndex(subtitle, -1) {
		tag := cosyBreathTag(subtitle[span[0]:span[1]])
		if tag == "" || len(words) == 0 {
			continue
		}
		at := breathPosition(text, words, subtitle[:span[0]], subtitle[span[1]:])
		if at < last {
			continue
		}
		out.WriteString(text[last:at])
		out.WriteString(" " + tag + " ")
		last = at
	}
	if out.Len() == 0 {
		return text
	}
	out.WriteString(text[last:])
	return strings.Join(strings.Fields(out.String()), " ")
}
