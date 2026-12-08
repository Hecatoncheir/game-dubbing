package dub

import "strings"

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
