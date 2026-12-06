package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"game-dubbing/internal/activity"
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

func (v *voskText) hasAmbiguity(text string) bool {
	for _, token := range textUnits.FindAllString(text, -1) {
		if len(v.variants[strings.ToLower(token)]) > 1 {
			return true
		}
	}
	return false
}

func (v *voskText) contextStress(ctx context.Context, text, original string) (string, error) {
	if !v.hasAmbiguity(text) {
		return text, nil
	}
	key := [2]string{text, original}
	if known, ok := v.stresses[key]; ok {
		return known, nil
	}
	var b strings.Builder
	end := 0
	for _, span := range textUnits.FindAllStringIndex(text, -1) {
		options := v.variants[strings.ToLower(text[span[0]:span[1]])]
		if len(options) < 2 {
			continue
		}
		marked := text[:span[0]] + "⟦" + text[span[0]:span[1]] + "⟧" + text[span[1]:]
		var choices []string
		for option := range options {
			choices = append(choices, option)
		}
		slices.Sort(choices)
		near := stressClause(text, span)
		choice, err := chooseStress(ctx, near, marked, original, choices)
		if err != nil {
			return "", err
		}
		activity.Printf(ctx, "Ударение по контексту: %s\n", choice)
		// Вставляем знак в исходное слово, сохраняя регистр для BERT.
		offset := strings.IndexByte(choice, '+')
		b.WriteString(text[end : span[0]+offset])
		b.WriteByte('+')
		end = span[0] + offset
	}
	b.WriteString(text[end:])
	if v.stresses == nil {
		v.stresses = make(map[[2]string]string)
	}
	v.stresses[key] = b.String()
	return b.String(), nil
}

func stressClause(text string, span []int) string {
	before, after := text[:span[0]], text[span[1]:]
	start := strings.LastIndexAny(before, ".!?…;") + 1
	// Для многобайтного знака берём начало следующей руны.
	for start < len(before) && before[start]&0xc0 == 0x80 {
		start++
	}
	end := strings.IndexAny(after, ".!?…;")
	if end < 0 {
		end = len(after)
	}
	return strings.TrimSpace(before[start:] + "⟦" + text[span[0]:span[1]] + "⟧" + after[:end])
}

// Для частых омографов формулируем выбор через значение. Варианты фонем
// всегда берутся из установленного словаря, в том числе для остальных слов.
var stressMeanings = map[string]string{
	"з+амок": "крепость, дворец", "зам+ок": "устройство для запирания",
	"м+ука": "страдание", "мук+а": "продукт для выпечки",
	"пл+ачу": "проливаю слёзы", "плач+у": "отдаю деньги",
	"+атлас": "сборник карт", "атл+ас": "блестящая ткань",
	"д+ороги": "ценны, близки", "дор+оги": "пути для движения",
}

func chooseStress(ctx context.Context, clause, text, original string, choices []string) (string, error) {
	const rules = "Ответь номером значения или ударения слова из списка по смыслу предложения. Плюс перед гласной обозначает ударение. Верни номер в поле stress."
	var prompt strings.Builder
	// В соседней фразе тот же омограф может иметь другое значение.
	if clause == strings.TrimSpace(strings.Trim(text, ".!?…;")) || len(strings.Fields(clause)) == 1 {
		fmt.Fprintf(&prompt, "Контекст: %s\nИсходный текст: %s\n", text, original)
	}
	fmt.Fprintf(&prompt, "Предложение: %s\nЧто означает выделенное слово в этом предложении?\n", clause)
	var ids []string
	for i, word := range choices {
		id := strconv.Itoa(i + 1)
		ids = append(ids, id)
		label := stressMeanings[word]
		if label == "" {
			label = word
		}
		fmt.Fprintf(&prompt, "%s — %s.\n", id, label)
	}
	for i := 0; i < 2; i++ {
		data, err := requestChatField(ctx, "stress", rules, prompt.String(), 42+i, ids...)
		if err != nil {
			return "", err
		}
		var reply struct{ Stress string }
		if json.Unmarshal([]byte(data), &reply) == nil {
			index := slices.Index(ids, strings.TrimSpace(reply.Stress))
			if index >= 0 {
				return choices[index], nil
			}
		}
	}
	return "", fmt.Errorf("не удалось выбрать словарное ударение в %q из %v", text, choices)
}
