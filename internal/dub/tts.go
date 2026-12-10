package dub

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

type ttsEngine uint8

const (
	cosyVoice ttsEngine = iota
	qwenTTS
	sileroTTS
	voxCPM
	fishS2
	spero
	omniVoice
	mmsRussian
	piperTTS
	engineCount
)

var engineChoices = [...]ttsEngine{fishS2, omniVoice, spero, voxCPM, cosyVoice, qwenTTS, sileroTTS, mmsRussian, piperTTS}

var engineNames = [engineCount]struct{ id, label string }{
	cosyVoice:  {"cosyvoice3", "CosyVoice 3"},
	qwenTTS:    {"qwen3-tts", "Qwen3-TTS"},
	sileroTTS:  {"silero", "Silero TTS + OpenVoice V2"},
	voxCPM:     {"voxcpm2", "VoxCPM2"},
	fishS2:     {"fish-s2-pro", "Fish Audio S2 Pro"},
	spero:      {"spero-1", "Spero-1"},
	omniVoice:  {"omnivoice", "OmniVoice"},
	mmsRussian: {models.MMSRussian, "MMS-TTS · русский"},
	piperTTS:   {models.Piper, "Piper · русские голоса"},
}

func (e ttsEngine) id() string     { return engineNames[e].id }
func (e ttsEngine) String() string { return engineNames[e].label }

func presetEngineID(id string) string {
	if id == models.MMSRussian || id == models.Piper {
		return id
	}
	return ""
}

func (e ttsEngine) presetVoice() bool  { return e == mmsRussian || e == piperTTS }
func (e ttsEngine) supportsLoRA() bool { return e != sileroTTS && !e.presetVoice() }

func (e ttsEngine) curatedLoRA() bool {
	return e == cosyVoice || e == voxCPM || e == fishS2 || e == spero || e == omniVoice
}

func (e ttsEngine) prepare(ctx context.Context) (*models.CosyRuntime, error) {
	if e == omniVoice {
		return models.PrepareOmni(ctx)
	}
	if e == spero {
		return models.PrepareSpero(ctx)
	}
	if e == fishS2 {
		return models.PrepareFish(ctx)
	}
	if e == voxCPM {
		return models.PrepareVox(ctx)
	}
	return models.PrepareCosy(ctx)
}

func (e ttsEngine) defaultDevice() models.Device {
	if e.presetVoice() {
		return models.CPU
	}
	if e.curatedLoRA() {
		return models.CosyAuto
	}
	return models.Hybrid
}

type engineKey struct{}

func withEngine(ctx context.Context, e ttsEngine) context.Context {
	return context.WithValue(ctx, engineKey{}, e)
}

func engineFrom(ctx context.Context) ttsEngine {
	engine, ok := ctx.Value(engineKey{}).(ttsEngine)
	if !ok {
		return omniVoice
	}
	return engine
}

func (m *dashboard) selection() context.Context {
	return withEngine(models.WithDevice(m.ctx, m.device), m.engine)
}

func cosyPrompt(text string) string {
	// Сохраняем пунктуацию и ё. Служебные пометки ударений убираем перед синтезом CosyVoice.
	text = acuteVowel.ReplaceAllString(text, "+$1")
	return qwenWord.ReplaceAllStringFunc(text, func(word string) string {
		before, after, ok := strings.Cut(withCapitalStress(word), "+")
		if !ok {
			return word
		}
		if before == "" {
			return after
		}
		return before + strings.ToLower(after)
	})
}

func (e ttsEngine) prompt(text, subtitle string) string {
	switch e {
	case qwenTTS:
		return qwenPrompt(text)
	case sileroTTS:
		return sileroPrompt(text)
	case voxCPM, fishS2, spero, omniVoice, mmsRussian, piperTTS:
		return cosyPrompt(text)
	default:
		return cosyBreathing(cosyPrompt(text), subtitle)
	}
}

func (p *profile) synthesizeTake(ctx context.Context, l lineSpec, o options, dir string) (string, error) {
	reference := p.file(p.Paths.Original, p.Characters[l.Character].Reference)
	subtitle, err := optionalText(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil {
		return "", err
	}
	if addedDubEcho(subtitle, o.text) {
		return "", fmt.Errorf("%w: %s", errUnusableTake, echoProblem)
	}
	if engineFrom(ctx).curatedLoRA() {
		o.subtitle = subtitle
	}
	if _, ok := p.adapters[l.Character]; !ok && engineFrom(ctx).supportsLoRA() {
		return "", fmt.Errorf("не проверен адаптер %s для %s", l.Character, engineFrom(ctx))
	}
	return p.synthesize(ctx, l, reference, p.takeAdapter(l.Character), o, dir)
}

func (p *profile) takeAdapter(name string) string {
	s := p.adapters[name]
	if s.AdapterSHA != "" {
		return p.adapterFile(name, s.Input)
	}
	return ""
}

func (p *profile) synthesize(ctx context.Context, l lineSpec, reference, adapter string, o options, dir string) (string, error) {
	character := l.Character
	mode := "по образцу"
	if adapter != "" {
		mode = "LoRA и образец"
	}
	switch engineFrom(ctx) {
	case sileroTTS:
		return p.synthesizeSilero(ctx, character, reference, o, dir)
	case qwenTTS:
		return p.synthesizeQwen(ctx, character, o, dir, reference, adapter, mode)
	case mmsRussian, piperTTS:
		return p.synthesizePreset(ctx, character, o, dir)
	}
	engine := engineFrom(ctx)
	prompt := engine.prompt(o.text, o.subtitle)
	if engine == voxCPM {
		reference = o.reference
		direction, err := p.savedVoxDirection(ctx, l.ID, prompt, o)
		if err != nil {
			return "", err
		}
		activity.Printf(ctx, "VoxCPM2 · инструкция по подаче · %s\n", direction)
		prompt = "(" + direction + ")" + prompt
	}
	voice := ""
	if engine == spero {
		var err error
		voice, err = p.speroVoice(ctx, reference)
		if err != nil {
			return "", err
		}
		mode += " · " + voice
	}
	transcript := ""
	if engine == fishS2 || engine == spero || engine == omniVoice {
		reference = o.reference
		transcript = strings.TrimSpace(o.english)
		if transcript == "" && l.ID != "" {
			var err error
			transcript, err = p.sourceText(l.ID)
			if err != nil {
				return "", err
			}
		}
		if strings.TrimSpace(transcript) == "" {
			var asr transcriber
			lang := p.SourceLanguage
			if lang == "" {
				lang = "auto"
			}
			var err error
			transcript, err = asr.recognize(ctx, reference, lang)
			if err != nil {
				return "", fmt.Errorf("расшифровка образца %s: %w", engine, err)
			}
		}
	}
	if engine == fishS2 {
		o.english = transcript
		direction, err := p.savedDirection(ctx, l.ID, prompt, o, fishS2)
		if err != nil {
			return "", err
		}
		prompt = fishPrompt(prompt, direction)
	}
	if o.enginePrompt != nil {
		*o.enginePrompt = prompt
	}
	activity.Printf(ctx, "%s · %s · %s · текст для синтеза: «%s»\n", engine, character, mode, prompt)
	out := filepath.Join(dir, "synth.wav")
	err := p.synthesizeCosy(ctx, reference, prompt, out, adapter, transcript, voice)
	if errors.Is(err, models.ErrInaudible) {
		return "", fmt.Errorf("%w: %w", errUnusableTake, err)
	}
	return out, err
}

func (p *profile) synthesizePreset(ctx context.Context, character string, o options, dir string) (string, error) {
	engine := engineFrom(ctx)
	voice := ""
	if engine == piperTTS {
		voice = o.piperVoice
		if voice == "" {
			voice = p.piperVoice(character)
		}
	}
	prompt := engine.prompt(o.text, o.subtitle)
	if o.enginePrompt != nil {
		*o.enginePrompt = prompt
	}
	activity.Action(ctx, engine.String()+" · синтез на CPU")
	label := character
	if voice != "" {
		label += " · " + voice
	}
	activity.Printf(ctx, "%s · %s · текст для синтеза: «%s»\n", engine, label, prompt)
	r, err := models.PreparePreset(ctx, engine.id(), voice)
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "synth.wav")
	if err := r.Synthesize(ctx, voice, prompt, out); err != nil {
		return "", err
	}
	return out, nil
}

func (p *profile) piperVoice(character string) string {
	if voice := p.Characters[character].PiperVoice; voice != "" {
		return voice
	}
	return models.DefaultPiperVoice
}

func (p *profile) closeCosy() {
	p.releaseCosy()
	p.cosyCPUOnly = false
}

func (p *profile) releaseCosy() {
	p.cosy.Close()
	p.cosy = nil
	if p.cosyGuard != nil {
		p.cosyGuard.close()
		p.cosyGuard = nil
	}
}

func (p *profile) synthesizeCosy(ctx context.Context, reference, text, out, adapter, transcript, voice string) error {
	if recovering, _ := ctx.Value(ramRecoveryKey{}).(bool); recovering && !p.cosy.Loaded() {
		if voices, ok := ctx.Value(chatVoicesKey{}).(chatVoices); ok && voices.speech != nil {
			voices.speech.close()
		}
	}
	return p.onCosyDevice(ctx, func(ctx context.Context) error {
		return p.recordCosy(ctx, reference, text, out, adapter, transcript, voice)
	})
}

func (p *profile) recordCosy(ctx context.Context, reference, text, out, adapter, transcript, voice string) error {
	minimum := uint64(4096 * mib)
	if p.cosy.Loaded() {
		minimum = 512 * mib
	} else if engineFrom(ctx) == fishS2 {
		if err := waitForSpeechRAM(ctx, fishStartupHeadroom(ctx)); err != nil {
			return err
		}
		if err := checkFishStartupRAM(ctx); err != nil {
			return err
		}
	} else if err := waitForSpeechRAM(ctx, 7*1024*mib); err != nil {
		return err
	}
	g, _ := ctx.Value(vramKey{}).(*vramGuard)
	if g != nil {
		g.evictCosy = nil
	}
	budget, err := speechBudget(ctx, minimum, 512*mib, "Озвучка "+engineFrom(ctx).String())
	if err != nil {
		return err
	}
	if p.cosy == nil {
		p.cosy, err = engineFrom(ctx).prepare(ctx)
		if err != nil {
			return err
		}
	}
	err = p.cosy.Synthesize(ctx, reference, text, out, adapter, transcript, voice, budget)
	if err == nil && g != nil && p.cosyGuard == nil {
		g.evictCosy = p.closeCosy
	}
	return err
}

func (p *profile) onCosyDevice(ctx context.Context, run func(context.Context) error) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}

	if models.DeviceFrom(ctx) != models.CosyAuto {
		return run(ctx)
	}
	if p.cosyCPUOnly {
		return run(models.WithDevice(ctx, models.CPU))
	}
	if _, err := desktopReserve(); err != nil {
		return err
	}
	if p.cosyGuard == nil {
		p.cosyGuard = newVRAMGuard(models.WithDevice(ctx, models.GPU))
	}
	err := context.Cause(p.cosyGuard.ctx)
	if err == nil {
		err = run(p.cosyGuard.ctx)
		if cause := context.Cause(p.cosyGuard.ctx); cause != nil && (err == nil || activity.Canceled(err)) {
			err = cause
		}
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if !errors.Is(err, models.ErrDeviceUnavailable) && !errors.Is(err, models.ErrCosyVRAM) && !models.InterruptedInference(err) {
		return err
	}
	p.closeCosy()
	p.cosyCPUOnly = true
	activity.Retryf(ctx, "%s переходит на CPU до конца операции · %v\n", engineFrom(ctx), err)
	return run(models.WithDevice(ctx, models.CPU))
}

func (p *profile) synthesizeQwen(ctx context.Context, character string, o options, dir, reference, adapter, mode string) (string, error) {
	prompt := qwenTTS.prompt(o.text, o.subtitle)
	if p.qwen == nil {
		runtime, err := models.PrepareQwen(ctx)
		if err != nil {
			return "", err
		}
		p.qwen = runtime
	}
	duration, err := clipDuration(ctx, o.reference)
	if err != nil {
		return "", err
	}
	frames := min(1800, max(96, int(duration*25)+64, len([]rune(prompt))*4))
	activity.Printf(ctx, "Qwen3-TTS · %s · %s · текст для синтеза: «%s»\n", character, mode, prompt)
	return qwenTake(ctx, dir, frames, func(path string, seed int) error {
		if _, err := speechBudget(ctx, 2560*mib, 512*mib, "Озвучка Qwen3-TTS"); err != nil {
			return err
		}
		return p.qwen.Synthesize(ctx, reference, prompt, adapter, path, frames, seed)
	})
}

// Silero принимает плюс перед ударной гласной, в том числе в начале слова.
func sileroPrompt(text string) string {
	text = acuteVowel.ReplaceAllString(text, "+$1")
	return qwenWord.ReplaceAllStringFunc(text, func(word string) string {
		before, after, ok := strings.Cut(withCapitalStress(word), "+")
		if !ok {
			return word
		}
		return before + "+" + strings.ToLower(after)
	})
}

func (p *profile) highVoice(ctx context.Context, reference string) (bool, error) {
	if high, ok := p.highVoices[reference]; ok {
		return high, nil
	}
	track, err := voiceContour(ctx, reference, false)
	if err != nil {
		return false, err
	}
	high := voiceCenter(track).pitch >= 12*math.Log2(165)
	if p.highVoices == nil {
		p.highVoices = make(map[string]bool)
	}
	p.highVoices[reference] = high
	return high, nil
}

func (p *profile) speroVoice(ctx context.Context, reference string) (string, error) {
	high, err := p.highVoice(ctx, reference)
	if err != nil {
		return "", err
	}
	if high {
		return "spero-f1", nil
	}
	return "spero-m1", nil
}

func (p *profile) synthesizeSilero(ctx context.Context, character, reference string, o options, dir string) (string, error) {
	if p.silero == nil {
		runtime, err := models.PrepareSilero(ctx)
		if err != nil {
			return "", err
		}
		p.silero = runtime
	}
	high, err := p.highVoice(ctx, reference)
	if err != nil {
		return "", err
	}
	speaker := "aidar"
	if high {
		speaker = "kseniya"
	}
	prompt := sileroTTS.prompt(o.text, o.subtitle)
	activity.Action(ctx, "Silero TTS синтезирует речь")
	activity.Printf(ctx, "Silero TTS · %s · %s · текст для синтеза: «%s»\n", character, speaker, prompt)
	budget, err := speechBudget(ctx, 768*mib, 256*mib, "Озвучка Silero TTS")
	if err != nil {
		return "", err
	}
	raw := filepath.Join(dir, "silero.wav")
	if err := p.silero.Synthesize(ctx, prompt, speaker, raw, budget); err != nil {
		return "", err
	}
	samples, err := readVoice(ctx, raw)
	if err != nil {
		return "", err
	}
	r := o.tone
	if r == nil {
		r = &recorder{}
		defer r.close()
	}
	r.target = p.voices[character].vector
	r.reference = reference
	out := filepath.Join(dir, "openvoice.wav")
	return out, r.transfer(ctx, out, samples)
}
