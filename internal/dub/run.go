package dub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
	"github.com/spf13/pflag"
)

type options struct {
	maxSpeed                                   *float64
	reference, output, text, previous, english string
	speaker                                    int
	voice                                      []float32
}

func parseArgs(args []string) (options, error) {
	var o options
	flags := pflag.NewFlagSet("game-dubbing", pflag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Запуск: game-dubbing ОРИГИНАЛ.wav РЕЗУЛЬТАТ.wav --text 'Русская реплика' [параметры]")
		flags.PrintDefaults()
	}
	flags.StringVar(&o.text, "text", "", "Русский текст реплики")
	flags.Bool("exact-text", true, "Для совместимости. Русский текст всегда озвучивается дословно.")
	flags.StringVar(&o.english, "english", "", "Исходная реплика для выбора ударений и сопоставления смысловых частей")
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

func deviceArgs(ctx context.Context, args []string) (context.Context, []string, error) {
	if len(args) == 0 || (args[0] != "--device" && !strings.HasPrefix(args[0], "--device=")) {
		return ctx, args, nil
	}
	name, attached := strings.CutPrefix(args[0], "--device=")
	args = args[1:]
	if !attached {
		if len(args) == 0 {
			return ctx, nil, errors.New("после --device укажите gpu или cpu")
		}
		name, args = args[0], args[1:]
	}
	switch strings.ToLower(name) {
	case "gpu":
		return models.WithDevice(ctx, models.GPU), args, nil
	case "cpu":
		return models.WithDevice(ctx, models.CPU), args, nil
	default:
		return ctx, nil, fmt.Errorf("неизвестное устройство %q, выберите gpu или cpu", name)
	}
}

func Run(ctx context.Context, args []string) error {
	ctx, args, err := deviceArgs(ctx, args)
	if err != nil {
		return err
	}
	activity.Log(ctx, "Выбор устройства при запуске", "устройство", models.DeviceFrom(ctx))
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
	activity.Log(ctx, "Озвучка WAV", "оригинал", o.reference, "результат", o.output, "устройство", models.DeviceFrom(ctx))
	return withRAM(ctx, func(ctx context.Context) error {
		return resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
			speech := recorder{reference: o.reference, speaker: o.speaker}
			defer speech.close()
			return activity.CommandError(ctx, render(ctx, o, &speech))
		})
	})
}

func render(ctx context.Context, o options, speech *recorder) error {
	if err := validatePaths(o); err != nil {
		return err
	}
	ref, err := probe(ctx, o.reference)
	if err != nil {
		return err
	}
	activity.Printf(ctx, "Оригинал        %.5f с\n", ref.seconds())
	dir, err := os.MkdirTemp(filepath.Dir(o.output), ".dispatch-dub-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	speech.originalText = o.english
	recording := o.previous
	if recording == "" {
		recording = filepath.Join(dir, "voice.wav")
		if err := speech.record(ctx, o.text, recording, o.voice); err != nil {
			return err
		}
	}
	audio, err := probe(ctx, recording)
	if err != nil {
		return err
	}
	spoken := speech.frontend.readingFor(o.text)
	activity.Printf(ctx, "Исходная фраза  %.3f с  %s\n", audio.seconds(), spoken)
	activity.Action(ctx, "Подгонка дубля к длительности оригинала")
	if err := fit(ctx, recording, ref, dir, o); err != nil {
		return err
	}
	activity.Printf(ctx, "Озвучено «%s». Сохранено %d отсчётов в %s.\n",
		spoken, ref.Frames, o.output)
	return nil
}
