package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"game-dubbing/internal/activity"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"game-dubbing/internal/dispatch"
	"game-dubbing/internal/models"
)

type needs uint16

const (
	voices needs = 1 << iota
	speech
	asr
	chat
	vorbis
	pakReader
	accents
	training
	fitAudio
	everything = voices | speech | asr | chat | vorbis | pakReader | accents | training | fitAudio
)

func needed(p *profile, stage string) needs {
	if stage == "lora" && !p.engine.supportsLoRA() {
		return 0
	}
	if stage == "subtitles" {
		return pakReader
	}
	var n needs
	if stage == "stress" {
		if p.lineCount(accentStage) < p.Progress.Adapted {
			return accents
		}
		return 0
	}
	if stage == "text" || stage == "adapt" || stage == "render" || stage == "build" {
		if missing, _ := p.missingSubtitles(); len(missing) > 0 {
			return pakReader
		}
	}
	if stage == improveStage || stage == "build" && p.engine.curatedLoRA() {
		for name := range p.adapters {
			if p.needsCosyUpgrade(name) {
				n |= training | asr
				break
			}
		}
		if stage == improveStage {
			return n
		}
	}
	if p.needsAdapters(stage) {
		for name := range p.corpora {
			n |= p.adapterNeeds(name)
		}
		if stage == "lora" {
			return n
		}
	}
	if stage != "pack" {
		if !p.engine.presetVoice() || stage == "characters" {
			for _, s := range p.Progress.Characters {
				if s == "pending" {
					n |= voices
					break
				}
			}
		}
		if stage == "characters" {
			return n
		}
		for _, line := range p.Lines {
			s := p.Progress.Lines[line.ID]
			if stage != "text" && s.Adapted && s.AccentText == "" {
				n |= accents
			}
			if s.State == "ready" || s.State == "blocked" {
				continue
			}
			if s.State == "pending_source" {
				n |= asr
			}
			if !s.Translated && !s.Official {
				n |= chat
			}
			if stage == "text" {
				continue
			}
			if !s.Adapted {
				n |= accents | speech
				if stage == "adapt" && !line.Exact && !p.canTryOfficial(line.ID, s) {
					n |= chat
				}
			}
			if stage != "adapt" {
				n |= speech | fitAudio
				if !line.Exact {
					n |= accents
				}
			}
		}
	}
	if (stage == "build" && (p.Progress.Archive != "ready" || p.Progress.Pending > 0)) || (stage == "pack" && !p.Progress.archiveCurrent()) {
		pkg := p.Package
		if stage == "pack" {
			pkg = p.availablePackage()
		}
		for _, f := range pkg.Files {
			if f.Format != "wav" {
				n |= vorbis
				break
			}
		}
	}
	if stage == "adapt" && p.needsReading {
		n |= chat
	}
	return n
}

func (p *profile) adapterNeeds(name string) needs {
	c := p.corpora[name]
	if _, ok := p.adapters[name]; ok || !enoughClips(len(c.clips), c.seconds) {
		return 0
	}
	for _, clip := range c.clips {
		if !p.verifiedClip(clip) {
			return training | asr
		}
	}
	return training
}

func (p *profile) canTryOfficial(id string, s lineState) bool {
	if !s.Official {
		return false
	}
	source, err := p.sourceText(id)
	if err != nil {
		return false
	}
	official := p.references.Russian(id, source)
	if official == "" || strings.ContainsAny(official, "()[]{}") {
		return false
	}
	if !s.Translated {
		return true
	}
	text, err := readTextFile(p.file(p.Paths.TranslateText, id+".txt"))
	return err == nil && text == official
}

func (p *profile) hasUnreadableLine(ctx context.Context) bool {
	for _, line := range p.Lines {
		state := p.Progress.Lines[line.ID]
		if ctx.Err() != nil {
			return false
		}
		if state.Adapted || state.State == "ready" || state.State == "blocked" {
			continue
		}
		text, _ := readTextFile(p.file(p.Paths.TranslateText, line.ID+".txt"))
		if text == "" && state.Official {
			source, _ := p.sourceText(line.ID)
			text = p.references.Russian(line.ID, source)
		}
		if text == "" {
			continue
		}
		text = p.spokenText(subtitleDirection.ReplaceAllString(text, " "))
		if len(readingSpans(text)) > 0 {
			return true
		}
	}
	return false
}

type requirement struct {
	name  string
	uses  needs
	ready bool
	// Встроенное действие или имя пакета Arch Linux.
	fix string
}
type environment []requirement

func (e environment) missing(n needs) environment {
	var result environment
	for _, c := range e {
		if c.uses&n != 0 && !c.ready {
			result = append(result, c)
		}
	}
	return result
}

func onPath(name string) bool { _, err := exec.LookPath(name); return err == nil }

const ollamaURL = "http://127.0.0.1:11434/api/"

func ollamaStatus(ctx context.Context) (online, hasModel bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ollamaURL+"tags", nil)
	if err != nil {
		return
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var tags struct{ Models []struct{ Name string } }
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&tags) != nil {
		return
	}
	for _, m := range tags.Models {
		if strings.EqualFold(m.Name, model) {
			return true, true
		}
	}
	return true, false
}

func environmentStatus(ctx context.Context) (environment, error) {
	s, err := models.Inspect(activity.CheckRange(ctx, "Базовые модели", 0, 0.2))
	if err != nil {
		return nil, err
	}
	activity.CheckPoint(ctx, "Ollama и программы", 0.2)
	online, hasModel := ollamaStatus(ctx)
	platform := runtime.GOOS == "linux" && runtime.GOARCH == "amd64"
	cfg, ffmpegErr := exec.CommandContext(ctx, "ffmpeg", "-buildconf").CombinedOutput()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ffmpegReady := ffmpegErr == nil
	conf := string(cfg)
	e := environment{
		{"Linux x86-64", voices | speech | accents | training, platform, "platform"},
		{"FFmpeg", voices | speech | asr | vorbis | training, ffmpegReady, "ffmpeg"},
		{"FFmpeg · libsoxr", voices | speech, strings.Contains(conf, "--enable-libsoxr"), "ffmpeg"},
		{"FFmpeg · libvorbis", vorbis, strings.Contains(conf, "--enable-libvorbis"), "ffmpeg"},
		{"ffprobe", speech | vorbis, onPath("ffprobe"), "ffmpeg"},
		{"Rubber Band", fitAudio, onPath("rubberband"), "rubberband"},
		{"ONNX Runtime · " + models.DeviceFrom(ctx).Speech().String(), voices, s.Runtime, "encoder"},
		{"OpenVoice V2 · отпечатки", voices, s.Encoder, "encoder"},
		{"RUAccent · ударения", accents, s.RUAccent, "accent"},
		{"ONNX Runtime для RUAccent", accents, s.AccentRuntime, "accent"},
		{"Whisper · модель", asr, s.WhisperModel, "whisper"},
		{"whisper-cli · " + models.DeviceFrom(ctx).Speech().String(), asr, s.WhisperCLI, "whisper"},
		{"Ollama · локальный сервер", chat, online, "serve"},
		{"GigaChat · модель в Ollama", chat, hasModel, "pull"},
	}
	if engineFrom(ctx) == sileroTTS {
		e = append(e, requirement{"OpenVoice V2 · перенос тембра", speech, s.Runtime && s.Encoder && s.Converter && s.Watermark, "openvoice"})
	}
	e = append(e, ttsRequirements(activity.CheckRange(ctx, engineFrom(ctx).String(), 0.25, 0.95))...)
	activity.CheckPoint(ctx, "Системные библиотеки", 0.95)
	if models.DeviceFrom(ctx) == models.GPU {
		native := voices | asr
		if !engineFrom(ctx).curatedLoRA() {
			native |= speech
		}
		info, gpuErr := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=name", "--format=csv,noheader").Output()
		e = append(e,
			requirement{"GPU NVIDIA · драйвер", native | speech | training, gpuErr == nil && len(strings.TrimSpace(string(info))) > 0, "nvidia-driver"},
			requirement{"Библиотеки CUDA 13", native, models.CUDAInstalled(), "cuda"},
		)
		if !s.WhisperCLI {
			e = append(e, requirement{"Компилятор CUDA · nvcc", asr, onPath("nvcc"), "cuda"})
		}
	}
	if !online && !onPath("ollama") {
		pkg := "ollama"
		if models.DeviceFrom(ctx) == models.GPU || (models.DeviceFrom(ctx) != models.CPU && onPath("nvidia-smi")) {
			pkg = "ollama-cuda"
		}
		e = append(e, requirement{"Ollama · программа", chat, false, pkg})
	}
	if !s.WhisperCLI {
		for _, tool := range []struct{ name, pkg string }{{"cmake", "cmake"}, {"cc", "gcc"}, {"c++", "gcc"}} {
			e = append(e, requirement{tool.name, asr, onPath(tool.name), tool.pkg})
		}
		e = append(e, requirement{"Make или Ninja", asr, onPath("make") || onPath("ninja"), "make"})
	}
	return e, ctx.Err()
}

func ttsRequirements(ctx context.Context) environment {
	engine := engineFrom(ctx)
	if engine.presetVoice() {
		runtime, weights := models.PresetStatus(ctx, engine.id())
		return environment{
			{engine.String() + " · синтез CPU", speech, runtime && weights, engine.id()},
			{"uv · установка библиотек " + engine.String(), speech, runtime || onPath("uv"), "uv"},
		}
	}
	if engineFrom(ctx) == sileroTTS {
		runtime, weights := models.SileroStatus(ctx)
		return environment{
			{"Silero TTS v5 · русский синтез " + models.DeviceFrom(ctx).Speech().String(), speech, runtime && weights, "silero"},
			{"uv · установка библиотек Silero", speech, runtime || onPath("uv"), "uv"},
		}
	}
	if engineFrom(ctx) == qwenTTS {
		qwen, trainer := models.QwenStatus(ctx)
		return environment{
			{"Qwen3-TTS 0.6B Base и llama-tts", speech, qwen, "qwen"},
			{"Обучение LoRA Qwen · PyTorch", training, trainer, "trainer"},
			{"uv · установка средств обучения", training, trainer || onPath("uv"), "uv"},
		}
	}
	status := models.CosyStatus
	id, label := "cosy", engine.String()
	if engine == omniVoice {
		status = models.OmniStatus
		id = omniVoice.id()
	}
	if engine == spero {
		status = models.SperoStatus
		id = "spero-1"
	}
	if engine == fishS2 {
		status = models.FishStatus
		id = "fish-s2-pro"
	}
	if engine == voxCPM {
		status = models.VoxStatus
		id = "voxcpm2"
	}
	runtime, weights := status(activity.CheckRange(ctx, "Файлы синтеза", 0, 0.99))
	trainCtx := ctx
	if models.TrainingGPU(ctx) {
		trainCtx = models.WithDevice(ctx, models.GPU)
	}
	same := models.DeviceFrom(trainCtx).Speech() == models.DeviceFrom(ctx).Speech()
	trainer := runtime
	if !same {
		trainer, _ = status(activity.CheckRange(trainCtx, "Среда обучения", 0.99, 1))
	}
	e := environment{{"DNSMOS · отбор чистых голосов", training, models.CosyQualityReady(trainCtx), "dnsmos"}}
	speechUses := speech
	name := label + " · веса и синтез " + models.DeviceFrom(ctx).Speech().String()
	if same {
		speechUses |= training
		name += " и LoRA"
	} else {
		uses, title := training, label+" · веса и обучение LoRA "
		if models.DeviceFrom(ctx) == models.CosyAuto {
			uses |= speech
			title = label + " · озвучка и обучение LoRA "
		}
		e = append(e, requirement{title + models.DeviceFrom(trainCtx).Speech().String(), uses, weights && trainer, id + "-trainer"})
	}
	e = append(e, requirement{name, speechUses, weights && runtime, id})
	var install needs
	if !runtime {
		install |= speech
	}
	if !trainer {
		if models.DeviceFrom(ctx) == models.CosyAuto {
			install |= speech
		}
		install |= training
	}
	if install != 0 {
		e = append(e, requirement{"uv · установка библиотек " + label, install, onPath("uv"), "uv"})
	}
	if install != 0 && (engine == fishS2 || engine == spero) {
		e = append(e, requirement{"tar · распаковка " + label, install, onPath("tar"), "tar"})
	}
	if install != 0 && engine == cosyVoice {
		e = append(e,
			requirement{"Компилятор C++ для библиотек CosyVoice", install, onPath("c++"), "gcc"},
			requirement{"tar · распаковка CosyVoice", install, onPath("tar"), "tar"})
	}
	return e
}

type installStep struct {
	label string
	run   func(context.Context) error
}

func terminalCommand(args ...string) installStep {
	return installStep{strings.Join(args, " "), func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		// sudo передаёт прерывание менеджеру пакетов и ждёт завершения транзакции.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		if run, ok := ctx.Value(terminalKey{}).(func(*exec.Cmd) error); ok {
			return run(cmd)
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}}
}

func installPlan(missing environment) ([]installStep, error) {
	var pkgs []string
	presets := map[string]bool{}
	var omniSynth, omniTrainer, speroSynth, speroTrainer bool
	var dns, vox, voxTrainer, fish, fishTrainer bool
	var encoder, accent, whisper, server, giga, repak, qwen, trainer, cosy, cosyTrainer, silero, openvoice bool
	for _, c := range missing {
		switch c.fix {
		case "nvidia-driver":
			return nil, fmt.Errorf("озвучка на GPU требует работающего драйвера NVIDIA. Проверьте nvidia-smi или выберите CPU клавишей D в меню")
		case "platform":
			return nil, fmt.Errorf("комплект моделей для синтеза требует Linux x86-64")
		case "silero":
			silero = true
		case models.MMSRussian, models.Piper:
			presets[c.fix] = true
		case "openvoice":
			openvoice = true
		case "omnivoice":
			omniSynth = true
		case "omnivoice-trainer":
			omniTrainer = true
		case "spero-1":
			speroSynth = true
		case "spero-1-trainer":
			speroTrainer = true
		case "fish-s2-pro":
			fish = true
		case "fish-s2-pro-trainer":
			fishTrainer = true
		case "voxcpm2":
			vox = true
		case "voxcpm2-trainer":
			voxTrainer = true
		case "dnsmos":
			dns = true
		case "cosy":
			cosy = true
		case "cosy-trainer":
			cosyTrainer = true
		case "qwen":
			qwen = true
		case "trainer":
			trainer = true
		case "repak":
			repak = true
		case "encoder":
			encoder = true
		case "accent":
			accent = true
		case "whisper":
			whisper = true
		case "serve":
			server = true
		case "pull":
			giga = true
		default:
			if !slices.Contains(pkgs, c.fix) {
				pkgs = append(pkgs, c.fix)
			}
		}

	}
	var steps []installStep
	if len(pkgs) > 0 {
		if !onPath("pacman") {
			return nil, fmt.Errorf("установите системные пакеты через менеджер дистрибутива и повторите проверку: %s", strings.Join(pkgs, ", "))
		}
		steps = append(steps, terminalCommand(append([]string{"sudo", "pacman", "-S", "--needed"}, pkgs...)...))
	}
	if silero {
		steps = append(steps, installStep{"Подготовить Silero TTS v5 для озвучки", func(ctx context.Context) error { _, err := models.PrepareSilero(ctx); return err }})
	}
	for _, engine := range []ttsEngine{mmsRussian, piperTTS} {
		if presets[engine.id()] {
			steps = append(steps, installStep{"Подготовить " + engine.String() + " для озвучки", func(ctx context.Context) error {
				_, err := models.PreparePreset(ctx, engine.id(), "")
				return err
			}})
		}
	}
	if openvoice {
		steps = append(steps, installStep{"Скачать OpenVoice V2 для переноса тембра и ONNX Runtime", func(ctx context.Context) error { _, err := models.OpenVoice(ctx); return err }})
		encoder = false
	}
	if omniSynth {
		steps = append(steps, installStep{"Подготовить OmniVoice для озвучки", func(ctx context.Context) error { _, err := models.PrepareOmni(ctx); return err }})
	}
	if omniTrainer {
		steps = append(steps, installStep{"Подготовить OmniVoice для обучения LoRA", func(ctx context.Context) error {
			if models.TrainingGPU(ctx) {
				ctx = models.WithDevice(ctx, models.GPU)
			}
			_, err := models.PrepareOmni(ctx)
			return err
		}})
	}
	if speroSynth {
		steps = append(steps, installStep{"Подготовить Spero-1 и Qwen3-TTS 1.7B Base", func(ctx context.Context) error { _, err := models.PrepareSpero(ctx); return err }})
	}
	if speroTrainer {
		steps = append(steps, installStep{"Подготовить Spero-1 для GPU и LoRA", func(ctx context.Context) error {
			if models.TrainingGPU(ctx) {
				ctx = models.WithDevice(ctx, models.GPU)
			}
			_, err := models.PrepareSpero(ctx)
			return err
		}})
	}
	if fish {
		steps = append(steps, installStep{"Подготовить Fish S2 Pro для озвучки", func(ctx context.Context) error { _, err := models.PrepareFish(ctx); return err }})
	}
	if fishTrainer {
		steps = append(steps, installStep{"Подготовить Fish S2 Pro для GPU и LoRA", func(ctx context.Context) error {
			if models.TrainingGPU(ctx) {
				ctx = models.WithDevice(ctx, models.GPU)
			}
			_, err := models.PrepareFish(ctx)
			return err
		}})
	}
	if vox {
		steps = append(steps, installStep{"Подготовить VoxCPM2 для озвучки", func(ctx context.Context) error { _, err := models.PrepareVox(ctx); return err }})
	}
	if voxTrainer {
		steps = append(steps, installStep{"Подготовить VoxCPM2 для GPU и LoRA", func(ctx context.Context) error {
			if models.TrainingGPU(ctx) {
				ctx = models.WithDevice(ctx, models.GPU)
			}
			_, err := models.PrepareVox(ctx)
			return err
		}})
	}
	if cosy {
		steps = append(steps, installStep{"Подготовить CosyVoice 3 для озвучки", func(ctx context.Context) error { _, err := models.PrepareCosy(ctx); return err }})
	}
	if dns {
		steps = append(steps, installStep{"Подготовить DNSMOS для отбора реплик", models.PrepareCosyQuality})
	}
	if cosyTrainer {
		steps = append(steps, installStep{"Подготовить окружение CosyVoice 3 для GPU и LoRA", func(ctx context.Context) error {
			if models.TrainingGPU(ctx) {
				ctx = models.WithDevice(ctx, models.GPU)
			}
			_, err := models.PrepareCosy(ctx)
			return err
		}})
	}
	if qwen {
		steps = append(steps, installStep{"Подготовить Qwen3-TTS и llama-tts", func(ctx context.Context) error { _, err := models.PrepareQwen(ctx); return err }})
	}
	if trainer {
		steps = append(steps, installStep{"Подготовить средства обучения LoRA", func(ctx context.Context) error { _, err := models.PrepareQwenTrainer(ctx); return err }})
	}
	if repak {
		steps = append(steps, installStep{"Скачать repak 0.2.3 для чтения архивов Dispatch", dispatch.InstallRepak})
	}
	if server {
		if !onPath("systemctl") {
			return nil, fmt.Errorf("запустите ollama serve и повторите проверку")
		}
		steps = append(steps, terminalCommand("sudo", "systemctl", "start", "ollama.service"))
	}
	if encoder {
		steps = append(steps, installStep{"Скачать ONNX Runtime и кодировщик голоса OpenVoice V2", func(ctx context.Context) error { _, err := models.VoiceEncoder(ctx); return err }})
	}
	if accent {
		steps = append(steps, installStep{"Подготовить RUAccent и словари ударений для CPU", func(ctx context.Context) error { _, err := models.Accent(ctx); return err }})
	}
	if whisper {
		steps = append(steps, installStep{"Подготовить Whisper и whisper-cli", func(ctx context.Context) error { _, _, err := models.Whisper(ctx); return err }})
	}
	if giga {
		label := "Скачать " + model
		if server {
			label = "Проверить GigaChat и при необходимости скачать модель"
		}
		steps = append(steps, installStep{label, func(ctx context.Context) error { return prepareGigaChat(ctx, server) }})
	}
	return steps, nil
}

func prepareGigaChat(ctx context.Context, startingServer bool) error {
	if startingServer {
		for attempt := 0; attempt < 20; attempt++ {
			online, installed := ollamaStatus(ctx)
			if installed {
				return nil
			}
			if online {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	return pullGigaChat(ctx)
}

func runInstall(ctx context.Context, steps []installStep) error {
	lease, err := models.EngineLease(engineFrom(ctx).id(), false)
	if err != nil {
		return err
	}
	defer lease.Close()
	for i, s := range steps {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, installStage, i, len(steps), s.label)
		activity.Printf(ctx, "\n[%d/%d] %s\n", i+1, len(steps), s.label)
		if err := activity.CommandError(ctx, s.run(ctx)); err != nil {
			return fmt.Errorf("%s: %w", s.label, err)
		}
		activity.Step(ctx, installStage, i+1, len(steps), "")
	}
	return nil
}

func printEnvironment(w io.Writer, e environment) {
	for _, c := range e {
		state := "готово"
		if !c.ready {
			state = "требуется подготовка"
		}
		fmt.Fprintf(w, "  %-32s  %s\n", c.name, state)
	}
}
