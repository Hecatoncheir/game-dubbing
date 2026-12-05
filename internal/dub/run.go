package dub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/spf13/pflag"
)

type options struct {
	reference, output, text, english, previous string
	speaker                                    int
	exactText                                  bool
}

func parseArgs(args []string) (options, error) {
	var o options
	flags := pflag.NewFlagSet("game-dubbing", pflag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Запуск: game-dubbing ОРИГИНАЛ.wav РЕЗУЛЬТАТ.wav --text 'Русская реплика' [параметры]")
		flags.PrintDefaults()
	}
	flags.StringVar(&o.text, "text", "", "Русский текст реплики")
	flags.BoolVar(&o.exactText, "exact-text", false, "Сохранить утверждённые слова и подогнать только темп")
	flags.StringVar(&o.english, "english", "", "Английский текст для сверки смысла")
	flags.StringVar(&o.previous, "previous", "", "Готовая озвучка исходного русского текста тем же голосом")
	flags.IntVar(&o.speaker, "speaker", 0, "Исходный голос Vosk, от 0 до 4")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() != 2 || strings.TrimSpace(o.text) == "" || o.speaker < 0 || o.speaker > 4 {
		flags.Usage()
		return o, errors.New("нужны два пути к WAV, непустой текст и номер голоса от 0 до 4")
	}
	o.reference, o.output = flags.Arg(0), flags.Arg(1)
	return o, nil
}

type take struct {
	Text    string
	Seconds float64
	path    string
}

func measure(ctx context.Context, text, path string) (take, error) {
	audio, err := probe(ctx, path)
	if err != nil {
		return take{}, err
	}
	return take{text, audio.seconds(), path}, nil
}

func choose(ctx context.Context, o options, speech *recorder, target float64) (take, error) {
	var best take
	var err error
	if o.previous == "" {
		best, err = speech.record(ctx, o.text, 0)
	} else {
		best, err = measure(ctx, o.text, o.previous)
	}
	if err != nil {
		return take{}, err
	}
	fmt.Printf("Исходная фраза  %.3f с  %s\n", best.Seconds, best.Text)
	if o.exactText {
		return best, nil
	}
	takes := []take{best}
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(best.Text)): true}
	for attempt := 1; attempt <= 3 && math.Abs(best.Seconds/target-1) > 0.02; attempt++ {
		fmt.Printf("GigaChat подбирает формулировки, попытка %d\n", attempt)
		phrases, err := rephrase(ctx, o, target, takes, best, attempt)
		if err != nil {
			return take{}, err
		}
		start := len(takes)
		for _, phrase := range phrases {
			text := strings.TrimSpace(phrase)
			key := strings.ToLower(text)
			if seen[key] || strings.IndexFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
				continue
			}
			seen[key] = true
			recorded, err := speech.record(ctx, text, len(takes))
			if errors.Is(err, errPronunciation) {
				fmt.Printf("Пропускаю вариант «%s»: %v\n", text, err)
				continue
			}
			if err != nil {
				return take{}, err
			}
			takes = append(takes, recorded)
			fmt.Printf("Вариант         %.3f с  %s\n", recorded.Seconds, text)
		}
		approved, err := review(ctx, o, takes[start:])
		if err != nil {
			return take{}, err
		}
		for _, candidate := range approved {
			if math.Abs(candidate.Seconds-target) < math.Abs(best.Seconds-target) {
				best = candidate
			}
		}
	}
	return best, nil
}

func validatePaths(o options) error {
	out, err := os.Stat(o.output)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, path := range []string{o.reference, o.previous} {
		if path == "" {
			continue
		}
		in, err := os.Stat(path)
		if err != nil {
			return err
		}
		if os.SameFile(in, out) {
			return errors.New("укажите выходной файл отдельно от входных записей")
		}
	}
	return nil
}

func Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		if !interactiveTerminal() {
			fmt.Println("Для пакетной сборки используйте команду build.")
			return doctor(ctx)
		}
		return runUI(ctx)
	}
	if commandHelp(args) {
		fmt.Print(cliHelp)
		return nil
	}
	switch args[0] {
	case "ui", "doctor", "build":
		if commandHelp(args[1:]) {
			fmt.Print(cliHelp)
			return nil
		}
		if err := noArgs(args[0], args[1:]); err != nil {
			return err
		}
		switch args[0] {
		case "ui":
			return runUI(ctx)
		case "doctor":
			return doctor(ctx)
		default:
			return runAllGames(ctx, "Games")
		}
	case "game":
		return runGame(ctx, args[1:])
	}
	o, err := parseArgs(args)
	if err != nil {
		return err
	}
	speech := recorder{reference: o.reference, speaker: o.speaker}
	defer speech.close()
	_, err = render(ctx, o, &speech)
	return err
}

func render(ctx context.Context, o options, speech *recorder) (string, error) {
	if err := validatePaths(o); err != nil {
		return "", err
	}
	ref, err := probe(ctx, o.reference)
	if err != nil {
		return "", err
	}
	fmt.Printf("Оригинал        %.5f с\n", ref.seconds())
	dir, err := os.MkdirTemp(filepath.Dir(o.output), ".dispatch-dub-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	speech.dir = dir
	best, err := choose(ctx, o, speech, ref.seconds())
	if err != nil {
		return "", err
	}
	if err := fit(ctx, best.path, ref, dir, o.output); err != nil {
		return "", err
	}
	fmt.Printf("Выбрана фраза «%s». Изменение темпа %+.2f %%. Сохранено %d отсчётов в %s.\n",
		best.Text, (best.Seconds/ref.seconds()-1)*100, ref.Frames, o.output)
	return best.Text, nil
}
