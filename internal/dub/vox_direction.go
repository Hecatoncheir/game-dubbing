package dub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
)

// Версия входит в имя файла. Меняем её при изменении правил распознавания
// шёпота, пауз или составления инструкции.
const voxDirectionVersion = "voxcpm2-direction-v1"
const dubInstructionsDir = "translate_text_for_dub_instructions"

func (p *profile) directionFile(id, key string) (string, error) {
	root, oldDir := p.root, ".game-dubbing/voxcpm2/directions"
	if id == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root, oldDir = filepath.Join(cache, "game-dubbing", "voxcpm2"), "directions"
	}
	name := filepath.Join(id, key+".txt")
	path := filepath.Join(root, dubInstructionsDir, name)
	old := filepath.Join(root, oldDir, name)
	return path, moveFileIfMissing(old, path)
}

func (p *profile) savedVoxDirection(ctx context.Context, id, spoken string, o options) (string, error) {
	return p.savedDirection(ctx, id, spoken, o, voxCPM)
}

func (p *profile) savedDirection(ctx context.Context, id, spoken string, o options, engine ttsEngine) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	audio, err := fileDigest(o.reference)
	if err != nil {
		return "", err
	}
	key := signature(voxDirectionVersion, audio, spoken, o.subtitle, o.forceWhisper, o.noIntonation)
	if engine == fishS2 {
		if o.noIntonation {
			return "", nil
		}
		key = "fish-" + signature("fish-direction-v1", audio, spoken, o.subtitle, o.english, o.forceWhisper)
	}
	path, cacheErr := p.directionFile(id, key)
	if cacheErr == nil {
		var saved string
		saved, cacheErr = readTextFile(path)
		if cacheErr == nil && saved != "" {
			activity.Printf(ctx, "%s · инструкция прочитана из %s\n", engine, path)
			return saved, nil
		}
		if errors.Is(cacheErr, os.ErrNotExist) {
			cacheErr = nil
		}
	}
	track, err := voiceContour(ctx, o.reference, true)
	if err != nil {
		return "", err
	}
	var direction string
	if engine == fishS2 {
		direction = fishDirection(track, o)
	} else {
		direction = voxDirection(track, o)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cacheErr == nil {
		cacheErr = atomicWrite(path, []byte(direction+"\n"))
	}
	if cacheErr != nil {
		activity.Printf(ctx, "%s · инструкция доступна только для текущего дубля · %v\n", engine, cacheErr)
	} else {
		activity.Printf(ctx, "%s · инструкция сохранена в %s\n", engine, path)
	}
	return direction, nil
}

// Модель воспринимает указание в скобках как описание подачи. Сомнительную
// классификацию оставляем на усмотрение модели, которая также получает оригинал.
func voxDirection(track []voiceFrame, o options) string {
	cues := []string{"Match the speaker's natural pacing and delivery in the reference."}
	if !o.noIntonation && (o.forceWhisper || detectDelivery(track) == whisperedSpeech) {
		cues = append(cues, "Use a close, hushed whisper throughout.")
	}
	if len(contourPhrasing(track).pauses) > 0 {
		cues = append(cues, "Keep the pauses between phrases.")
	}
	ending := strings.TrimRight(strings.TrimSpace(cosyPrompt(o.text)), "»”\"') ")
	switch {
	case strings.HasSuffix(ending, "?"), strings.HasSuffix(ending, "?!"), strings.HasSuffix(ending, "!?"):
		cues = append(cues, "Phrase this as a natural question.")
	case strings.HasSuffix(ending, "!"):
		cues = append(cues, "Emphasize the exclamation with the intensity of the reference.")
	case strings.HasSuffix(ending, "…"), strings.HasSuffix(ending, "..."):
		cues = append(cues, "Let the phrase trail off.")
	}
	for _, remark := range subtitleDirection.FindAllString(o.subtitle, -1) {
		switch cosyBreathTag(remark) {
		case "[sigh]":
			return strings.Join(cues, " ") + " Include a natural sigh."
		case "[breath]":
			return strings.Join(cues, " ") + " Take an audible breath."
		}
	}
	return strings.Join(cues, " ")
}

func fishDirection(track []voiceFrame, o options) string {
	cues := make([]string, 0, 2)
	switch {
	case o.forceWhisper || detectDelivery(track) == whisperedSpeech:
		cues = append(cues, "[whisper]")
	case len(track) > 0 && float64(len(strings.Fields(o.english))*contourRate)/float64(len(track)) >= 3.5:
		cues = append(cues, "[quick and conversational]")
	case strings.HasSuffix(strings.TrimSpace(o.text), "?"):
		cues = append(cues, "[questioning]")
	default:
		cues = append(cues, "[conversational]")
	}
	for _, remark := range subtitleDirection.FindAllString(o.subtitle, -1) {
		switch cosyBreathTag(remark) {
		case "[sigh]":
			return strings.Join(append(cues, "[sigh]"), " ")
		case "[breath]":
			return strings.Join(append(cues, "[inhale]"), " ")
		}
	}
	return strings.Join(cues, " ")
}

func fishPrompt(text, direction string) string {
	direction = strings.TrimSpace(direction)
	if direction == "" {
		return text
	}
	if !strings.HasPrefix(direction, "[") {
		direction = "[" + direction + "]"
	}
	return direction + " " + text
}
