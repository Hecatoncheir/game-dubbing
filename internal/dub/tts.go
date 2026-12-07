package dub

import (
	"context"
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
	// Сохраняем пунктуацию и ё. Служебные пометки Vosk и Qwen нужны только этим движкам.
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

func (p *profile) synthesizeTake(ctx context.Context, l lineSpec, o options, dir string) (string, error) {
	reference := p.file(p.Paths.Original, p.Characters[l.Character].Reference)
	if engineFrom(ctx) == cosyVoice {
		subtitle, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		o.subtitle = subtitle
	}
	adapter := ""
	if engineFrom(ctx) != sileroTTS {
		state, ok := p.adapters[l.Character]
		if !ok {
			return "", fmt.Errorf("не проверен адаптер %s для %s", l.Character, engineFrom(ctx))
		}
		if state.AdapterSHA != "" {
			adapter = p.adapterFile(l.Character, state.Input)
		}
	}
	return p.synthesize(ctx, l.Character, reference, adapter, o, dir)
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
	if p.cosy == nil {
		runtime, err := models.PrepareCosy(ctx)
		if err != nil {
			return "", err
		}
		p.cosy = runtime
	}
	prompt := cosyBreathing(cosyPrompt(o.text), o.subtitle)
	activity.Printf(ctx, "CosyVoice 3 · %s · %s · текст для синтеза: «%s»\n", character, mode, prompt)
	budget, err := speechBudget(ctx, 4096*mib, 512*mib, "Озвучка CosyVoice 3")
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "cosy.wav")
	return out, p.cosy.Synthesize(ctx, reference, prompt, out, adapter, budget)
}

func (p *profile) synthesizeQwen(ctx context.Context, character string, o options, dir, reference, adapter, mode string) (string, error) {
	prompt := qwenPrompt(o.text)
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
	prompt := sileroPrompt(o.text)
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
		r = &recorder{mode: conversionOnly}
		defer r.close()
	}
	r.target = p.voices[character].vector
	r.reference = reference
	out := filepath.Join(dir, "openvoice.wav")
	return out, r.transfer(ctx, out, samples)
}
