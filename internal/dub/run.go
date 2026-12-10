package dub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
	"github.com/spf13/pflag"
)

type options struct {
	naturalOnly                                bool
	timing                                     *takeTiming
	enginePrompt                               *string
	tone                                       *recorder
	delivery                                   *deliveryMode
	noIntonation, forceWhisper, transferPitch  bool
	maxSpeed                                   *float64
	reference, output, text, previous, english string
	subtitle                                   string
	piperVoice                                 string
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
	flags.StringVar(&o.english, "english", "", "Исходная реплика для сопоставления смысловых частей и интонации")
	flags.StringVar(&o.previous, "previous", "", "Готовая озвучка исходного русского текста тем же голосом")
	flags.StringVar(&o.piperVoice, "piper-voice", "", "Голос Piper: denis, dmitri, irina или ruslan")
	flags.BoolVar(&o.noIntonation, "no-intonation", false, "Только подогнать длительность и паузы")
	flags.BoolVar(&o.transferPitch, "transfer-pitch", false, "Перенести мелодику оригинала на обычную речь")
	flags.BoolVar(&o.forceWhisper, "whisper", false, "Озвучить шёпотом для ручной проверки")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if o.noIntonation && (o.forceWhisper || o.transferPitch) || o.forceWhisper && o.transferPitch {
		return o, errors.New("выберите один режим интонации")
	}
	if flags.NArg() != 2 || strings.TrimSpace(o.text) == "" {
		flags.Usage()
		return o, errors.New("нужны два пути к WAV, непустой текст")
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
	for len(args) > 0 {
		key, value, attached := strings.Cut(args[0], "=")
		if key != "--device" && key != "--tts" {
			break
		}
		args = args[1:]
		if !attached {
			if len(args) == 0 {
				return ctx, nil, fmt.Errorf("после %s укажите значение", key)
			}
			value, args = args[0], args[1:]
		}
		switch key {
		case "--tts":
			id := strings.ToLower(value)
			switch id {
			case "fish":
				id = fishS2.id()
			case "spero":
				id = spero.id()
			}
			idx := slices.IndexFunc(engineChoices[:], func(e ttsEngine) bool { return e.id() == id })
			if idx < 0 {
				ids := make([]string, 0, len(engineChoices))
				for _, engine := range engineChoices {
					ids = append(ids, engine.id())
				}
				return ctx, nil, fmt.Errorf("неизвестный движок %q, выберите %s", value, strings.Join(ids, ", "))
			}
			ctx = withEngine(ctx, engineChoices[idx])
		case "--device":
			switch strings.ToLower(value) {
			case "cosy-auto":
				ctx = models.WithDevice(ctx, models.CosyAuto)
			case "hybrid":
				ctx = models.WithDevice(ctx, models.Hybrid)
			case "cpu":
				ctx = models.WithDevice(ctx, models.CPU)
			case "gpu":
				ctx = models.WithDevice(ctx, models.GPU)
			default:
				return ctx, nil, fmt.Errorf("неизвестное устройство %q, выберите hybrid, cosy-auto, cpu или gpu", value)
			}
		}
	}
	ctx = models.WithDefaultDevice(ctx, engineFrom(ctx).defaultDevice())
	if engineFrom(ctx).presetVoice() && models.DeviceFrom(ctx) == models.CosyAuto {
		ctx = models.WithDevice(ctx, models.CPU)
	}
	if models.DeviceFrom(ctx) == models.CosyAuto && !engineFrom(ctx).curatedLoRA() {
		return ctx, nil, errors.New("режим cosy-auto доступен для OmniVoice, Spero-1, Fish S2 Pro, VoxCPM2 и CosyVoice 3")
	}
	return ctx, args, nil
}

func Run(ctx context.Context, args []string) error {
	ctx, args, err := deviceArgs(ctx, args)
	if err != nil {
		return err
	}
	activity.Log(ctx, "Режим запуска", "устройство", models.DeviceFrom(ctx), "движок", engineFrom(ctx))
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
	case "ui", "doctor", "build", "stress":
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
			return runAllGames(ctx, "Games", args[0])
		}
	case "prepare":
		if commandHelp(args[1:]) {
			fmt.Println("game-dubbing prepare [APPID]")
			return nil
		}
		return prepareCommand(ctx, args[1:])
	case "mcp":
		return runMCP(ctx, args[1:])
	case "mcp-worker":
		return runMCPWorker(ctx, args[1:])
	case "game":
		return runGame(ctx, args[1:])
	}
	o, err := parseArgs(args)
	if err != nil {
		return err
	}
	if o.piperVoice != "" {
		if engineFrom(ctx) != piperTTS {
			return errors.New("параметр --piper-voice требует --tts piper")
		}
		if !models.ValidPiperVoice(o.piperVoice) {
			return fmt.Errorf("неизвестный голос Piper %q", o.piperVoice)
		}
	}
	activity.Log(ctx, "Озвучка WAV", "оригинал", o.reference, "результат", o.output, "устройство", models.DeviceFrom(ctx))
	return withRAM(ctx, func(ctx context.Context) error {
		return resumeOnVRAM(ctx, func() int { return 0 }, func(ctx context.Context) error {
			var p profile
			defer p.closeCosy()
			defer beginLineMemory(ctx, o.reference)()
			if err := validatePaths(o); err != nil {
				return err
			}
			take := o
			if take.previous == "" {
				dir, err := os.MkdirTemp(filepath.Dir(o.output), ".dub-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(dir)
				take.previous, err = p.synthesize(ctx, lineSpec{Character: "образец WAV"}, o.reference, "", take, dir)
				if err != nil {
					return activity.CommandError(ctx, err)
				}
			}
			return activity.CommandError(ctx, render(ctx, take))
		})
	})
}

func render(ctx context.Context, o options) error {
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
	recording := o.previous
	audio, err := probe(ctx, recording)
	if err != nil {
		return err
	}
	spoken := o.text
	activity.Printf(ctx, "Исходная фраза  %.3f с  %s\n", audio.seconds(), spoken)
	activity.Action(ctx, "Подгонка дубля к длительности оригинала")
	timed := o
	timed.output = filepath.Join(dir, "timed.wav")
	if err := fit(ctx, recording, ref, dir, timed); err != nil {
		return err
	}
	if o.forceWhisper && audio.Channels > 2 {
		return errors.New("для шёпота нужна моно- или стереозапись")
	}
	result := timed.output
	if !o.noIntonation && audio.Channels <= 2 {
		result, err = finishDelivery(ctx, timed.output, o, dir)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(result, o.output); err != nil {
		return err
	}
	if o.timing == nil {
		activity.Printf(ctx, "Озвучено «%s». Сохранено %d отсчётов в %s.\n", spoken, ref.Frames, o.output)
	} else {
		o.timing.frames = ref.Frames
	}
	return nil
}
