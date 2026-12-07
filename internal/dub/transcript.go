package dub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

var errNoSpeech = errors.New("Whisper не обнаружил реплику")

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
	args := []string{"-m", a.weights, "-f", input, "-l", lang, "-nt", "-otxt", "-of", prefix}
	device := models.DeviceFrom(ctx).Speech()
	if device == models.CPU {
		args = append(args, "-ng", "-np")
	}
	if _, err := gpuBudget(ctx, 1024*mib, "Whisper"); err != nil {
		return "", err
	}
	info, err := os.Stat(input)
	if err != nil {
		return "", err
	}
	// После ffmpeg это моно PCM16, 32 000 байт на секунду записи.
	limit := 3*time.Minute + time.Duration(info.Size()/32000)*5*time.Second
	var out []byte
	err = models.RunInference(ctx, "Whisper", limit, func(call context.Context) error {
		var runErr error
		cmd := exec.CommandContext(call, a.binary, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 2 * time.Second
		out, runErr = cmd.CombinedOutput()
		return runErr
	})
	if err != nil {
		if stopped := activity.CommandError(ctx, err); errors.Is(stopped, context.Canceled) || errors.Is(stopped, context.DeadlineExceeded) {
			return "", context.Cause(ctx)
		}
		return "", fmt.Errorf("распознавание %s: %w\n%s", wav, err, out)
	}
	if device == models.GPU && !strings.Contains(string(out), "using CUDA") {
		return "", fmt.Errorf("%w: Whisper не подтвердил запуск на CUDA, проверьте драйвер или выберите CPU", models.ErrDeviceUnavailable)
	}
	activity.Printf(ctx, "Whisper · %s\n", device)
	text, err := readTextFile(prefix + ".txt")
	if err != nil {
		return "", err
	}
	text = strings.Join(strings.Fields(text), " ")
	if strings.IndexFunc(text, unicode.IsLetter) < 0 || strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		return "", errNoSpeech
	}
	return text, nil
}

func (p *profile) needsTranscript(id, source, wavHash string) bool {
	if source == "" {
		return true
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
	old := p.Progress.Lines[id]
	if text != "" {
		return p.inspectLine(l, old), nil
	}
	wav := p.file(p.Paths.Original, id+".wav")
	hash, err := fileDigest(wav)
	if err != nil {
		return lineState{}, err
	}
	official := p.references.Russian(id, source)
	if official == "" && p.needsTranscript(id, source, hash) {
		activity.Printf(ctx, "  Распознавание %s\n", id)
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
	text = official
	if text == "" {
		activity.Printf(ctx, "  Перевод %s\n", id)
		text, err = translate(ctx, source)
		if err != nil {
			return lineState{}, err
		}
	} else {
		activity.Printf(ctx, "  Официальный субтитр %s\n", id)
	}
	if err = atomicWrite(path, []byte(text+"\n")); err != nil {
		return lineState{}, err
	}
	old.GeneratedText, old.TranslationSource = signature(text), signature(source)
	return p.inspectLine(l, old), nil
}
