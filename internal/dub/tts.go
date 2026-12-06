package dub

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

type ttsEngine uint8

const (
	cosyVoice ttsEngine = iota
	qwenTTS
)

func (e ttsEngine) String() string {
	if e == qwenTTS {
		return "Qwen3-TTS"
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
	state, ok := p.adapters[l.Character]
	if !ok {
		return "", fmt.Errorf("не проверен адаптер %s для %s", l.Character, engineFrom(ctx))
	}
	adapter, mode := "", "по образцу"
	if state.AdapterSHA != "" {
		adapter = p.adapterFile(l.Character, state.Input)
		mode = "LoRA и образец"
	}
	return p.synthesize(ctx, l.Character, reference, adapter, mode, o, dir)
}

func (p *profile) synthesize(ctx context.Context, character, reference, adapter, mode string, o options, dir string) (string, error) {
	if engineFrom(ctx) == qwenTTS {
		return p.synthesizeQwen(ctx, character, o, dir, reference, adapter, mode)
	}
	if p.cosy == nil {
		runtime, err := models.PrepareCosy(ctx)
		if err != nil {
			return "", err
		}
		p.cosy = runtime
	}
	prompt := cosyPrompt(o.text)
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
