package dub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"game-dubbing/internal/activity"
)

type takeTiming struct {
	revised, review string
	frames          int64
}

var errUnusableTake = errors.New("непригодный дубль")

const shorterRules = "Ты редактор игрового дубляжа. Предложи в поле line одну более короткую разговорную русскую реплику. Сохрани значение оригинала и субтитра: кто что делает, кому, когда, условие, отрицание, имена, числа, тон и модальность. Если персонаж говорит, что может что-то сделать, передай именно способность («могу», «смогу»). Попробуй прямой глагол вместо длинной безличной конструкции. Будущее действие не выдавай за завершённое. Без ремарок, цифр, комментариев и новых фактов."
const meaningRules = "Можно ли актёру произнести предложенный вариант вместо русского субтитра в этой сцене? Оригинал на языке игры помогает понять контекст. Сравни, что персонаж сообщает или просит. Ответь в поле verdict: да, если действие, участники, условия и тон сохранены. Допускаются синонимы, подразумеваемое местоимение и замена безличной конструкции личной. Например, «Надо поторопиться» и «Надо спешить» равноценны. Ответь нет, если изменились смысл, адресат, имя, число, отрицание, время или модальность: «Можем уйти» и «Уйдём» различаются. При противоречии оригиналу или сомнении ответь нет."

// Короткий утвердительный ответ модели иногда пропускает превращение
// возможности или обязанности в обещание. Проверяем явные русские маркеры.
var ability = regexp.MustCompile(`(^|[^а-яё])(могу|можешь|может|можем|можете|могут|мог|могли|могла|могло|смог(у|ут|ла|ли|ло)?|смож(ешь|ет|ем|ете)|суме(ю|ешь|ет|ем|ете|ют|л|ла|ли|ть)|в силах|в состоянии|способ(ен|на|но|ны)|можно)([^а-яё]|$)`)
var necessity = regexp.MustCompile(`(^|[^а-яё])(надо|нужно|нужен|нужна|должен|должна|должны|должно|обязан[а-яё]*|необходимо|придётся|придется)([^а-яё]|$)`)

// В английском оригинале возможность бывает указана явно, даже когда
// официальный субтитр передаёт её свободнее. Сомнительную замену пропускаем.
var explicitAbility = regexp.MustCompile(`(?i)\b(i|we|you|he|she|they)\s+(can|could)\s+|\b(am|are|is|was|were)\s+able to\b`)

func losesModality(original, source, candidate string) bool {
	a, b := strings.ToLower(withoutStress(source)), strings.ToLower(withoutStress(candidate))
	if (ability.MatchString(a) || explicitAbility.MatchString(original)) && !ability.MatchString(b) {
		return true
	}
	return necessity.MatchString(a) && !necessity.MatchString(b)
}

// Ошибка необязательного запроса к языковой модели оставляет первый дубль.
// Отмена и нехватка ресурсов по-прежнему обрабатываются общим механизмом.
func shorteningChatError(ctx context.Context, err error) (string, error) {
	if cause := context.Cause(ctx); cause != nil {
		return "", cause
	}
	if errors.Is(err, errChatHeadroom) {
		activity.Printf(ctx, "Подбор короткой формулировки: %v\n", err)
		return "недостаточно ОЗУ для GigaChat, сохранена исходная формулировка", nil
	}
	if errors.Is(err, errRAM) || errors.Is(err, errVRAM) {
		return "", err
	}
	activity.Printf(ctx, "Подбор короткой формулировки: %v\n", err)
	return "GigaChat не завершил проверку", nil
}

func checkShortMeaning(ctx context.Context, source, original, wording, candidate string) (string, error) {
	if problem := adaptationProblem(wording, candidate); problem != "" {
		return problem, nil
	}
	if changesAddress(wording, candidate) {
		return "изменилась форма обращения", nil
	}
	if losesModality(original, wording, candidate) {
		return "утрачено указание на возможность или необходимость", nil
	}
	if strings.Contains(wording, "?") != strings.Contains(candidate, "?") {
		return "изменилась вопросительная форма", nil
	}
	activity.Action(ctx, "Проверка смысла короткой реплики")
	raw, err := requestChatField(ctx, "verdict", meaningRules, source+"\nПредложенный вариант: "+candidate, 42, "да", "нет")
	if err != nil {
		return "", err
	}
	var check struct{ Verdict string }
	if json.Unmarshal([]byte(raw), &check) != nil || !strings.EqualFold(strings.TrimSpace(check.Verdict), "да") {
		return "сохранение смысла не подтверждено", nil
	}
	return "", nil
}

func selectShortTake(ctx context.Context, english, subtitle, prepared string, exact bool, overflow *timingOverflow, try func(string) (string, error)) (takeTiming, error) {
	ctx = context.WithValue(ctx, optionalChatKey{}, true)
	shortest := overflow.needed
	fallback := func(reason string) takeTiming {
		return takeTiming{review: fmt.Sprintf("доступно %.3f с, кратчайший проверенный дубль %.3f с · %s", overflow.budget, shortest, reason)}
	}
	if exact {
		return fallback("дословная реплика"), nil
	}
	if subtitle == "" {
		subtitle = withoutStress(prepared)
	}
	source := fmt.Sprintf("Оригинал: %s\nРусский субтитр: %s\nПодготовленная реплика: %s", english, subtitle, withoutStress(prepared))
	wording := strings.TrimSpace(subtitleDirection.ReplaceAllString(subtitle, " "))
	var attempts []string
	key := func(s string) string { return strings.Join(transcriptWords(withoutStress(s)), " ") }
	seen := map[string]bool{key(prepared): true}
	syllables := max(1, int(float64(syllableCount(prepared))*overflow.budget/overflow.needed))
	for i := 0; i < 3; i++ {
		if err := ctx.Err(); err != nil {
			return takeTiming{}, err
		}
		activity.Printf(ctx, "GigaChat сокращает реплику до %.3f с · попытка %d/3\n", overflow.budget, i+1)
		prompt := fmt.Sprintf("%s\nДоступно %.3f с, первый дубль требует %.3f с. Предложи другой краткий вариант примерно на %d слогов.\n%s", source, overflow.budget, overflow.needed, syllables, strings.Join(attempts, "\n"))
		raw, err := requestChatField(ctx, "line", shorterRules, prompt, 52+i)
		if err != nil {
			reason, err := shorteningChatError(ctx, err)
			return fallback(reason), err
		}
		var reply struct{ Line string }
		if json.Unmarshal([]byte(raw), &reply) != nil {
			continue
		}
		candidate := cleanSpeechMarkup(reply.Line)
		k := key(candidate)
		attempts = append(attempts, "Уже предложено: "+candidate)
		if seen[k] {
			activity.Printf(ctx, "Отклонено «%s»: повтор формулировки\n", candidate)
			continue
		}
		problem, err := checkShortMeaning(ctx, source, english, wording, candidate)
		if err != nil {
			reason, err := shorteningChatError(ctx, err)
			return fallback(reason), err
		}
		if problem != "" {
			activity.Printf(ctx, "Отклонено «%s»: %s\n", candidate, problem)
			attempts = append(attempts, "Причина: "+problem)
			continue
		}
		// Отклонённая пунктуация не должна мешать замеру исправленной фразы.
		seen[k] = true
		marked, err := try(candidate)
		if err == nil {
			return takeTiming{revised: marked}, nil
		}
		var over *timingOverflow
		switch {
		case errors.As(err, &over):
			activity.Printf(ctx, "Короткий вариант «%s» · %s\n", candidate, over)
			shortest = min(shortest, over.needed)
			attempts = append(attempts, fmt.Sprintf("Измерено %.3f с, нужно ещё короче.", over.needed))
		case errors.Is(err, errUnusableTake), errors.Is(err, errPronunciation):
			activity.Printf(ctx, "Отклонено «%s»: %v\n", candidate, err)
			attempts = append(attempts, "Не удалось озвучить этот вариант.")
		default:
			return takeTiming{}, err
		}
	}
	return fallback("сохранена исходная формулировка"), nil
}

func (p *profile) renderTimedTake(ctx context.Context, l lineSpec, prepared string, o options, dir string) error {
	o.naturalOnly = true
	err := render(ctx, o)
	var over *timingOverflow
	if !errors.As(err, &over) {
		return err
	}
	activity.Printf(ctx, "Естественный темп · %s\n", over)
	subtitle, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	accent := o.tone
	if accent == nil {
		accent = &recorder{}
		defer accent.close()
	}
	try := func(candidate string) (string, error) {
		marked, err := accent.markForTake(ctx, p.spokenText(candidate))
		if err != nil {
			return "", err
		}
		// У каждого движка фиксированные имена выходных файлов. Первый дубль
		// остаётся в родительской директории и доступен после любого числа проб.
		attempt, err := os.MkdirTemp(dir, "short-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(attempt)
		take := o
		take.text = marked
		take.previous, err = p.synthesizeTake(ctx, l, take, attempt)
		if err != nil {
			return "", err
		}
		return marked, render(ctx, take)
	}
	decision, err := selectShortTake(ctx, o.english, subtitle, prepared, l.Exact, over, try)
	if err != nil {
		return err
	}
	o.timing.revised, o.timing.review = decision.revised, decision.review
	if decision.revised != "" {
		activity.Printf(ctx, "Короткий дубль помещается · «%s»\n", decision.revised)
		return nil
	}
	o.naturalOnly = false
	activity.Printf(ctx, "Подгонка темпа первого дубля · %s\n", decision.review)
	return render(ctx, o)
}
