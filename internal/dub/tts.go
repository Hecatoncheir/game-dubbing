package dub

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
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
	engineCount
)

func (e ttsEngine) String() string {
	switch e {
	case qwenTTS:
		return "Qwen3-TTS"
	case sileroTTS:
		return "Silero TTS + OpenVoice V2"
	}
	return "CosyVoice 3"
}

func (e ttsEngine) defaultDevice() models.Device {
	if e == cosyVoice {
		return models.CosyAuto
	}
	return models.Hybrid
}

type engineKey struct{}

func withEngine(ctx context.Context, e ttsEngine) context.Context {
	return context.WithValue(ctx, engineKey{}, e)
}

func engineFrom(ctx context.Context) ttsEngine {
	engine, _ := ctx.Value(engineKey{}).(ttsEngine)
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
	default:
		return cosyBreathing(cosyPrompt(text), subtitle)
	}
}

func (p *profile) synthesizeTake(ctx context.Context, l lineSpec, o options, dir string) (string, error) {
	reference := p.file(p.Paths.Original, p.Characters[l.Character].Reference)
	if engineFrom(ctx) == cosyVoice {
		subtitle, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		o.subtitle = subtitle
	}
	if _, ok := p.adapters[l.Character]; !ok && engineFrom(ctx) != sileroTTS {
		return "", fmt.Errorf("не проверен адаптер %s для %s", l.Character, engineFrom(ctx))
	}
	return p.synthesize(ctx, l.Character, reference, p.takeAdapter(l.Character), o, dir)
}

func (p *profile) takeAdapter(name string) string {
	s := p.adapters[name]
	if s.AdapterSHA != "" {
		return p.adapterFile(name, s.Input)
	}
	return ""
}

func (p *profile) synthesize(ctx context.Context, character, reference, adapter string, o options, dir string) (string, error) {
	mode := "по образцу"
	if adapter != "" {
		mode = "LoRA и образец"
	}
	switch engineFrom(ctx) {
	case sileroTTS:
		return p.synthesizeSilero(ctx, character, reference, o, dir)
	case qwenTTS:
		return p.synthesizeQwen(ctx, character, o, dir, reference, adapter, mode)
	}
	prompt := cosyVoice.prompt(o.text, o.subtitle)
	activity.Printf(ctx, "CosyVoice 3 · %s · %s · текст для синтеза: «%s»\n", character, mode, prompt)
	out := filepath.Join(dir, "cosy.wav")
	return out, p.synthesizeCosy(ctx, reference, prompt, out, adapter)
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

func (p *profile) synthesizeCosy(ctx context.Context, reference, text, out, adapter string) error {
	if recovering, _ := ctx.Value(ramRecoveryKey{}).(bool); recovering && !p.cosy.Loaded() {
		if voices, ok := ctx.Value(chatVoicesKey{}).(chatVoices); ok && voices.speech != nil {
			voices.speech.close()
		}
	}
	return p.onCosyDevice(ctx, func(ctx context.Context) error {
		return p.recordCosy(ctx, reference, text, out, adapter)
	})
}

func (p *profile) recordCosy(ctx context.Context, reference, text, out, adapter string) error {
	minimum := uint64(4096 * mib)
	if p.cosy.Loaded() {
		minimum = 512 * mib
	} else if err := waitForSpeechRAM(ctx, 7*1024*mib); err != nil {
		return err
	}
	g, _ := ctx.Value(vramKey{}).(*vramGuard)
	if g != nil {
		g.evictCosy = nil
	}
	budget, err := speechBudget(ctx, minimum, 512*mib, "Озвучка CosyVoice 3")
	if err != nil {
		return err
	}
	if p.cosy == nil {
		p.cosy, err = models.PrepareCosy(ctx)
		if err != nil {
			return err
		}
	}
	err = p.cosy.Synthesize(ctx, reference, text, out, adapter, budget)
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
	activity.Retryf(ctx, "CosyVoice 3 переходит на CPU до конца операции · %v\n", err)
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

func (p *profile) sileroSpeaker(ctx context.Context, reference string) (string, error) {
	if name := p.sileroSpeakers[reference]; name != "" {
		return name, nil
	}
	track, err := voiceContour(ctx, reference, false)
	if err != nil {
		return "", err
	}
	speaker := "aidar"
	if voiceCenter(track).pitch >= 12*math.Log2(165) {
		speaker = "kseniya"
	}
	if p.sileroSpeakers == nil {
		p.sileroSpeakers = make(map[string]string)
	}
	p.sileroSpeakers[reference] = speaker
	return speaker, nil
}

func (p *profile) synthesizeSilero(ctx context.Context, character, reference string, o options, dir string) (string, error) {
	if p.silero == nil {
		runtime, err := models.PrepareSilero(ctx)
		if err != nil {
			return "", err
		}
		p.silero = runtime
	}
	speaker, err := p.sileroSpeaker(ctx, reference)
	if err != nil {
		return "", err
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
