package dub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"game-dubbing/internal/activity"
)

type timedPhrase struct {
	text    string
	seconds float64
}

const timingTolerance = 0.10

type subtitleMode int

const (
	adaptWording subtitleMode = iota
	preferOfficial
	keepExact
)

func (t timedPhrase) timingHint(target float64) string {
	if t.seconds <= 0 {
		return ""
	}
	hint := fmt.Sprintf("\nБлижайший проверенный вариант: «%s» — %.3f с.", withoutStress(t.text), t.seconds)
	if math.Abs(t.seconds/target-1) <= timingTolerance {
		return hint + " Сохрани формулировку."
	}
	action := "Сократи формулировку."
	if t.seconds < target {
		action = "Используй более полное выражение той же мысли."
	}
	count := max(1, int(math.Round(float64(syllableCount(t.text))*target/t.seconds)))
	return fmt.Sprintf("%s %s Цель — около %d слогов.", hint, action, count)
}

func syllableCount(text string) int {
	var syllables int
	for _, r := range strings.ToLower(text) {
		if strings.ContainsRune("аеёиоуыэюя", r) {
			syllables++
		}
	}
	return syllables
}

func (p *profile) adaptationKey(line lineSpec, subtitle, originalHash string) string {
	return signature("adapt-v1", model, subtitle, p.spokenText(subtitle), originalHash, line.Character, line.Exact, p.Characters[line.Character].Speaker)
}

func (p *profile) adaptLine(ctx context.Context, line lineSpec, r *recorder, willRender bool) (lineState, error) {
	ctx = withChatVoices(ctx, p, r)
	subtitle, err := readTextFile(p.file(p.Paths.TranslateText, line.ID+".txt"))
	if err != nil {
		return lineState{}, err
	}
	if subtitle == "" {
		return lineState{}, errors.New("нет русского субтитра для адаптации")
	}
	wav := p.file(p.Paths.Original, line.ID+".wav")
	original, err := fileDigest(wav)
	if err != nil {
		return lineState{}, err
	}
	var text string
	if willRender {
		if _, err := clipDuration(ctx, wav); err != nil {
			return lineState{}, err
		}
		spoken, err := subtitleWords(subtitle)
		if err != nil {
			return lineState{}, err
		}
		text, err = r.markForTake(ctx, p.spokenText(spoken))
		if err != nil {
			return lineState{}, err
		}
		activity.Printf(ctx, "Текст для %s: «%s»\n", engineFrom(ctx), text)
	} else {
		text, err = p.adaptWithVoice(ctx, line, subtitle, wav, r)
		if err != nil {
			return lineState{}, err
		}
	}
	output := p.file(p.Paths.DubText, line.ID+".txt")
	if err := atomicWrite(output, []byte(text+"\n")); err != nil {
		return lineState{}, err
	}
	old := p.Progress.Lines[line.ID]
	old.AccentText = accentSignature(text)
	old.AdaptSource = p.adaptationKey(line, subtitle, original)
	return p.inspectLine(line, old), nil
}

func subtitleWords(subtitle string) (string, error) {
	text := strings.Join(strings.Fields(subtitleDirection.ReplaceAllString(subtitle, " ")), " ")
	if !contextWords.MatchString(text) {
		return "", errors.New("в исходном субтитре нет произносимого текста")
	}
	return text, nil
}

func (p *profile) adaptWithVoice(ctx context.Context, line lineSpec, subtitle, wav string, r *recorder) (string, error) {
	ref, err := probe(ctx, wav)
	if err != nil {
		return "", err
	}
	duration := ref.seconds()
	english, err := p.sourceText(line.ID)
	if err != nil {
		return "", err
	}
	reference := p.file(p.Paths.Original, p.Characters[line.Character].Reference)
	cached := make(map[string]timedPhrase)
	measure := func(text string) (timedPhrase, error) {
		if take, ok := cached[text]; ok {
			return take, nil
		}
		spoken, err := spokenReading(ctx, p.spokenText(text))
		if err != nil {
			return timedPhrase{}, err
		}
		if addedDubEcho(subtitle, spoken) {
			return timedPhrase{}, fmt.Errorf("%w: %s", errPronunciation, echoProblem)
		}
		marked, err := r.markForTake(ctx, spoken)
		if err != nil {
			return timedPhrase{}, err
		}
		// У каждой пробы свои пути: движки записывают WAV под фиксированными именами.
		attempt, err := os.MkdirTemp("", "game-dubbing-preview-")
		if err != nil {
			return timedPhrase{}, err
		}
		defer os.RemoveAll(attempt)
		o := options{text: marked, reference: wav, subtitle: subtitle, tone: r}
		path, err := p.synthesize(ctx, line, reference, p.takeAdapter(line.Character), o, attempt)
		if err != nil {
			return timedPhrase{}, err
		}
		voice, err := readVoice(ctx, path)
		if err != nil {
			return timedPhrase{}, err
		}
		if !audibleProbe(voice) {
			return timedPhrase{}, fmt.Errorf("%w: в пробе %s нет слышимого сигнала", errPronunciation, engineFrom(ctx))
		}
		take := timedPhrase{text: marked, seconds: float64(len(voice)) / voiceRate}
		if take.seconds > duration {
			// Как и при записи в игру, сначала пробуем уместить исходные слова без ускорения.
			o.naturalOnly, o.english, o.output = true, english, filepath.Join(attempt, "preview-fit.wav")
			var over *timingOverflow
			switch err := fit(ctx, path, ref, attempt, o); {
			case err == nil:
				take.seconds = duration
			case errors.As(err, &over):
				take.seconds = over.needed
			default:
				return timedPhrase{}, err
			}
		}
		cached[text] = take
		return take, nil
	}
	mode := adaptWording
	if line.Exact {
		mode = keepExact
	} else if subtitle == p.references.Russian(line.ID, english) {
		mode = preferOfficial
	}
	best, err := adaptSubtitle(ctx, subtitle, mode, duration, measure)
	if err != nil {
		return "", err
	}
	activity.Printf(ctx, "Текст для дубляжа: «%s». %s %.3f с, оригинал %.3f с.\n", best.text, engineFrom(ctx), best.seconds, duration)
	return best.text, nil
}

// Суммарно 10 мс сигнала громче −50 дБ исключают пустую пробу и одиночный щелчок.
func audibleProbe(voice []float32) bool {
	n := 0
	for _, x := range voice {
		if x > 0.0031623 || x < -0.0031623 {
			n++
			if n >= voiceRate/100 {
				return true
			}
		}
	}
	return false
}

const adaptationRules = "Ты редактор русского дубляжа. В поле line дай одну произносимую реплику на русском, которая умещается в указанное время при естественном темпе. Сохрани смысл, отрицания, факты, числа, имена и тон. Сохрани обращение на ты или вы и число адресатов. Убери актёрские ремарки и обозначения шумов. Запиши числа словами, имена — по звучанию. Длительность и количество слогов — служебные данные, исключи их из ответа. Если исходная формулировка уже подходит, верни её. Без добавления новых подробностей, слов-паразитов, пояснений или вариантов."

// Проверяем пары форм одного повелительного глагола: вернитесь/вернись, слушайте/слушай.
func changesAddress(source, candidate string) bool {
	words := func(text string) string {
		return " " + strings.Join(contextWords.FindAllString(strings.ToLower(text), -1), " ") + " "
	}
	a, b := words(source), words(candidate)
	for _, word := range strings.Fields(a + b) {
		var singular string
		switch {
		case strings.HasSuffix(word, "итесь"):
			singular = strings.TrimSuffix(word, "тесь") + "сь"
		case strings.HasSuffix(word, "йтесь"), strings.HasSuffix(word, "ьтесь"):
			singular = strings.TrimSuffix(word, "тесь") + "ся"
		case strings.HasSuffix(word, "йте"), strings.HasSuffix(word, "ите"), strings.HasSuffix(word, "ьте"):
			singular = strings.TrimSuffix(word, "те")
		default:
			continue
		}
		pluralForm, singularForm := " "+word+" ", " "+singular+" "
		if strings.Contains(a, pluralForm) && !strings.Contains(b, pluralForm) && strings.Contains(b, singularForm) ||
			strings.Contains(b, pluralForm) && !strings.Contains(a, pluralForm) && strings.Contains(a, singularForm) {
			return true
		}
	}
	return false
}

func faithfulAdaptation(ctx context.Context, subtitle, text string) (bool, error) {
	text = withoutStress(text)
	if changesAddress(subtitle, text) {
		return false, nil
	}
	const rules = "Сверь русский субтитр и предложенный дубль по смыслу. Длительность уже проверена. В поле verdict верни только да или нет. Да — если сохранены факты, имена, числа, отрицания, тон, адресат и форма обращения (ты/вы, один человек/группа). Допустимы более краткая фраза, запись чисел словами и удаление непроизносимых ремарок. Нет — если исчезли действие, предмет просьбы, условие, отрицание или часть сообщения, поменялся адресат или появилась новая мысль. Одного общего слова недостаточно для совпадения смысла. При сомнении верни нет."
	activity.Action(ctx, "GigaChat сверяет смысл и форму обращения")
	content, err := requestChatField(ctx, "verdict", rules, "Субтитр: "+subtitle+"\nПредложенный дубль: "+text, 42, "да", "нет")
	if err != nil {
		return false, err
	}
	var reply struct{ Verdict string }
	return json.Unmarshal([]byte(content), &reply) == nil && strings.EqualFold(strings.TrimSpace(reply.Verdict), "да"), nil
}

var numericLiteral = regexp.MustCompile(`\p{N}+(?:[.,:]\p{N}+)*`)

func addsNumber(subtitle, candidate string) bool {
	source := numericLiteral.FindAllString(strings.ReplaceAll(subtitle, ",", "."), -1)
	for _, n := range numericLiteral.FindAllString(strings.ReplaceAll(candidate, ",", "."), -1) {
		if !slices.Contains(source, n) {
			return true
		}
	}
	return false
}

func adaptSubtitle(ctx context.Context, subtitle string, mode subtitleMode, target float64, measure func(string) (timedPhrase, error)) (timedPhrase, error) {
	spokenSubtitle, err := subtitleWords(subtitle)
	if err != nil {
		return timedPhrase{}, err
	}
	if mode == keepExact {
		return measure(spokenSubtitle)
	}
	var best timedPhrase
	seen := map[string]bool{}
	hasDirections := spokenSubtitle != strings.Join(strings.Fields(subtitle), " ")
	if !hasDirections {
		take, err := measure(spokenSubtitle)
		if err != nil && !errors.Is(err, errPronunciation) {
			return best, err
		}
		if err == nil {
			if mode == preferOfficial && take.seconds > 0 && take.seconds <= target {
				activity.Printf(ctx, "Официальный субтитр помещается: %.3f из %.3f с. Сохраняю формулировку.\n", take.seconds, target)
				return take, nil
			}
			best = take
			seen[subtitle], seen[take.text] = true, true
		}
	}
	// Даже после удачной пробы другой формулировки возвращаемся именно к исходной.
	original := best
	fallback := func(reason string) (timedPhrase, error) {
		if hasDirections && original.text == "" && spokenSubtitle != "" && !strings.ContainsAny(spokenSubtitle, "()[]{}") {
			take, err := measure(spokenSubtitle)
			if err != nil && !errors.Is(err, errPronunciation) {
				return timedPhrase{}, err
			}
			if err == nil {
				original = take
			}
		}
		if original.text != "" {
			activity.Printf(ctx, "Использую исходный субтитр: %s.\n", reason)
		}
		return original, nil
	}
	base := fmt.Sprintf("Русский субтитр: %s\nДлительность оригинала: %.3f с.", subtitle, target)
	var feedback string
	for attempt := 0; attempt < 3; attempt++ {
		activity.Printf(ctx, "  GigaChat готовит текст на %.3f с, попытка %d\n", target, attempt+1)
		prompt := base + feedback + best.timingHint(target)
		if attempt == 0 && hasDirections {
			prompt += "\nДля первого замера выпиши дословно произносимые слова исходного субтитра, удалив ремарки."
		}
		content, err := requestChatField(ctx, "line", adaptationRules, prompt, 42+attempt)
		if err != nil {
			return best, err
		}
		var reply struct{ Line string }
		err = json.Unmarshal([]byte(content), &reply)
		text := cleanSpeechMarkup(reply.Line)
		problem := adaptationProblem(spokenSubtitle, text)
		if err != nil {
			problem = "не удалось прочитать ответ модели"
		}
		switch {
		case problem == "" && seen[text]:
			feedback = "\nЭтот вариант уже измерен. Попробуй другую формулировку с тем же смыслом."
		case problem == "":
			take, err := measure(text)
			if errors.Is(err, errPronunciation) {
				feedback = "\nСинтезатор не смог прочитать предложенный вариант. Запиши произношение русскими словами."
				continue
			}
			if err != nil {
				return best, err
			}
			seen[text], seen[take.text] = true, true
			feedback = fmt.Sprintf("\nПоследняя проба: «%s» — %.3f с. Предложи другой вариант ближе к длительности оригинала.", withoutStress(take.text), take.seconds)
			if best.text == "" || math.Abs(take.seconds-target) < math.Abs(best.seconds-target) {
				ok, err := faithfulAdaptation(ctx, subtitle, take.text)
				if err != nil {
					return best, err
				}
				if ok {
					best = take
				} else {
					problem = "сохранение смысла и формы обращения не подтверждено"
				}
			}
		}
		if problem != "" {
			safe, err := fallback(problem)
			if err != nil || safe.text != "" {
				return safe, err
			}
			feedback = "\nПредыдущий вариант отклонён: " + problem + ". Сохрани произносимый текст исходного субтитра."
			continue
		}
		if math.Abs(best.seconds/target-1) <= timingTolerance {
			break
		}
	}
	if best.text == "" {
		return timedPhrase{}, errors.New("GigaChat не подготовил произносимую русскую реплику за три попытки")
	}
	return best, nil
}
