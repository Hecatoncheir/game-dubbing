package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"game-dubbing/internal/models"
)

type transcriber struct {
	binary, weights string
	initErr         error
}

func (a *transcriber) recognize(ctx context.Context, wav, lang string) (string, error) {
	if a.binary == "" && a.initErr == nil {
		a.binary, a.weights, a.initErr = models.Whisper(ctx)
	}
	if a.initErr != nil {
		return "", a.initErr
	}
	dir, err := os.MkdirTemp("", "dispatch-asr-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "input.wav")
	if err = runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", wav, "-map", "0:a:0", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", input); err != nil {
		return "", err
	}
	prefix := filepath.Join(dir, "transcript")
	cmd := exec.CommandContext(ctx, a.binary, "-m", a.weights, "-f", input, "-l", lang, "-ng", "-np", "-nt", "-otxt", "-of", prefix)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("распознавание %s: %w\n%s", wav, err, out)
	}
	text, err := readTextFile(prefix + ".txt")
	if err != nil {
		return "", err
	}
	text = strings.Join(strings.Fields(text), " ")
	if strings.IndexFunc(text, unicode.IsLetter) < 0 || strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		return "", errors.New("Whisper не обнаружил реплику")
	}
	return text, nil
}

func (p *profile) needsTranscript(id, source, translation, wavHash string, oldLine lineState) bool {
	if source == "" {
		return translation == "" || oldLine.GeneratedText == signature(translation)
	}
	old, ok := p.Progress.Transcripts[id]
	return ok && old.Text == signature(source) && (old.Audio != wavHash || old.Language != p.SourceLanguage)
}

func (p *profile) prepareText(ctx context.Context, l lineSpec, a *transcriber) (lineState, error) {
	id := l.ID
	source, err := p.sourceText(id)
	if err != nil {
		return lineState{}, err
	}
	path := p.file(p.Paths.TranslateText, id+".txt")
	text, err := readTextFile(path)
	if err != nil && !os.IsNotExist(err) {
		return lineState{}, err
	}
	wav := p.file(p.Paths.Original, id+".wav")
	hash, err := fileDigest(wav)
	if err != nil {
		return lineState{}, err
	}
	old := p.Progress.Lines[id]
	official := p.references.Russian(id, source)
	if official == "" && p.needsTranscript(id, source, text, hash, old) {
		fmt.Println("  Распознавание", id)
		source, err = a.recognize(ctx, wav, p.SourceLanguage)
		if err != nil {
			return lineState{}, err
		}
		if err = atomicWrite(p.file(p.Paths.OriginalText, id+".txt"), []byte(source+"\n")); err != nil {
			return lineState{}, err
		}
		if p.Progress.Transcripts == nil {
			p.Progress.Transcripts = map[string]transcriptState{}
		}
		p.Progress.Transcripts[id] = transcriptState{Audio: hash, Text: signature(source), Language: p.SourceLanguage}
		if err = p.save(); err != nil {
			return lineState{}, err
		}
		official = p.references.Russian(id, source)
	}
	if !translationState(source, text, official, old).Translated {
		text = official
		if text == "" {
			fmt.Println("  Перевод", id)
			text, err = translate(ctx, source)
			if err != nil {
				return lineState{}, err
			}
		} else {
			fmt.Println("  Официальный субтитр", id)
		}
		if err = atomicWrite(path, []byte(text+"\n")); err != nil {
			return lineState{}, err
		}
		old.GeneratedText, old.TranslationSource = signature(text), signature(source)
	}
	return p.inspectLine(l, old), nil
}
