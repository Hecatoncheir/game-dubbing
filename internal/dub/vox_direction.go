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
	if err := ctx.Err(); err != nil {
		return "", err
	}
	audio, err := fileDigest(o.reference)
	if err != nil {
		return "", err
	}
	key := signature(voxDirectionVersion, audio, spoken, o.subtitle, o.forceWhisper, o.noIntonation)
	path, cacheErr := p.directionFile(id, key)
	if cacheErr == nil {
		var saved string
		saved, cacheErr = readTextFile(path)
		if cacheErr == nil && saved != "" {
			activity.Printf(ctx, "VoxCPM2 · инструкция прочитана из %s\n", path)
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
	direction := voxDirection(track, o)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cacheErr == nil {
		cacheErr = atomicWrite(path, []byte(direction+"\n"))
	}
	if cacheErr != nil {
		activity.Printf(ctx, "VoxCPM2 · инструкция доступна только для текущего дубля · %v\n", cacheErr)
	} else {
		activity.Printf(ctx, "VoxCPM2 · инструкция сохранена в %s\n", path)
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
