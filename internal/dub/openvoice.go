package dub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"

	"game-dubbing/internal/activity"
	ort "github.com/yalue/onnxruntime_go"
	"gonum.org/v1/gonum/dsp/fourier"
)

const voiceRate = 22050
const fftSize = 1024
const bins = fftSize/2 + 1
const hop = 256

func openToneConverter(path string, opts *ort.SessionOptions) (*ort.DynamicAdvancedSession, error) {
	graph, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// В закреплённом экспорте /enc_q/Constant_7 — скаляр FLOAT для
	// RandomNormalLike × tau. В ToneColorConverter.convert значение tau равно 0.3.
	// Проверка всего изменённого графа привязывает смещение к конкретному экспорту.
	const tauOffset = 81786
	const graphSHA = "c43478ef21ee8701c789d3f4f710b1fc60fd576e231042d288ffbe8c9bdf64f0"
	if len(graph) < tauOffset+4 || binary.LittleEndian.Uint32(graph[tauOffset:]) != math.Float32bits(1) {
		return nil, errors.New("неизвестный граф OpenVoice V2, выполните go run ./cmd/prepare-models")
	}
	binary.LittleEndian.PutUint32(graph[tauOffset:], math.Float32bits(0.3))
	if fmt.Sprintf("%x", sha256.Sum256(graph)) != graphSHA {
		return nil, errors.New("неверная контрольная сумма графа OpenVoice V2, выполните go run ./cmd/prepare-models")
	}
	return ort.NewDynamicAdvancedSessionWithONNXData(graph, []string{"spec", "spec_lengths", "src_g", "tgt_g"}, []string{"audio"}, opts)
}

func readVoice(ctx context.Context, path string) ([]float32, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", path, "-map", "0:a:0", "-ac", "1", "-af", "aresample=resampler=soxr", "-ar", "22050", "-f", "f32le", "pipe:1")
	cmd.Stderr = activity.Stderr(ctx)
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("чтение голоса: %w", err)
	}
	voice := make([]float32, len(raw)/4)
	err = binary.Read(bytes.NewReader(raw), binary.LittleEndian, voice)
	return voice, err
}

func writeVoice(ctx context.Context, path string, audio []float32) error {
	var pcm bytes.Buffer
	if err := binary.Write(&pcm, binary.LittleEndian, audio); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-f", "f32le", "-ar", "22050", "-ac", "1", "-i", "pipe:0", "-c:a", "pcm_s16le", path)
	cmd.Stdin = &pcm
	cmd.Stderr = activity.Stderr(ctx)
	return cmd.Run()
}

// Модуль спектра в порядке [кадр, частота], как для входа кодировщика тембра OpenVoice.
func spectrogram(samples []float32) ([]float32, error) {
	const pad = (fftSize - hop) / 2
	if len(samples) <= pad {
		return nil, errors.New("запись слишком коротка для окна OpenVoice V2")
	}
	padded := make([]float32, len(samples)+2*pad)
	copy(padded[pad:], samples)
	for i := 0; i < pad; i++ {
		padded[pad-1-i] = samples[i+1]
		padded[pad+len(samples)+i] = samples[len(samples)-2-i]
	}
	n := 1 + (len(padded)-fftSize)/hop
	out := make([]float32, n*bins)
	window := make([]float64, fftSize)
	for i := range window {
		window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/fftSize)
	}
	fft := fourier.NewFFT(fftSize)
	frame := make([]float64, fftSize)
	spectrum := make([]complex128, bins)
	for t := 0; t < n; t++ {
		for i := range frame {
			frame[i] = float64(padded[t*hop+i]) * window[i]
		}
		fft.Coefficients(spectrum, frame)
		for k, v := range spectrum {
			out[t*bins+k] = float32(math.Sqrt(real(v)*real(v) + imag(v)*imag(v) + 1e-6))
		}
	}
	return out, nil
}

func (r *recorder) embedding(ctx context.Context, spec []float32) ([]float32, error) {
	run := func() ([]float32, error) { return infer(ctx, r.encoder, tensor(spec, 1, int64(len(spec)/bins), bins)) }
	g, err := run()
	var short *arenaShortfall
	if errors.As(err, &short) && ctx.Err() == nil {
		// Это лимит сессии на момент загрузки моделей. Перед повтором
		// освобождаем старые арены и снова проверяем общий резерв GPU.
		need := r.encoderLimit + (short.requested - short.available)
		encoderOnly := r.converter == nil && r.vosk == nil
		activity.Printf(ctx, "OpenVoice: пересоздаю сессии GPU для этой реплики. Кодировщику нужно ещё %s.\n", readableSize(short.requested-short.available))
		r.close()
		r.startErr = r.start(ctx, encoderOnly, need)
		if r.startErr != nil {
			return nil, r.startErr
		}
		g, err = run()
	}
	if err != nil {
		return nil, fmt.Errorf("кодировщик тембра OpenVoice V2: %w", err)
	}
	if len(g) != 256 {
		return nil, errors.New("неверная размерность тембра OpenVoice V2")
	}
	return g, nil
}

func (r *recorder) convert(ctx context.Context, source []float32) ([]float32, error) {
	spec, err := spectrogram(source)
	if err != nil {
		return nil, err
	}
	g, err := r.embedding(ctx, spec)
	if err != nil {
		return nil, err
	}
	n := len(spec) / bins
	transposed := make([]float32, len(spec))
	for i, x := range spec {
		transposed[(i%bins)*n+i/bins] = x
	}
	audio, err := infer(ctx, r.converter, tensor(transposed, 1, bins, int64(n)), tensor([]int64{int64(n)}, 1), tensor(g, 1, 256, 1), tensor(r.target, 1, 256, 1))
	if err != nil {
		return nil, fmt.Errorf("перенос тембра OpenVoice V2: %w", err)
	}
	if err := r.mark(ctx, audio); err != nil {
		return nil, err
	}
	return audio, nil
}

// Штатная подпись OpenVoice начинается с нулевого блока и повторяется через блок.
func (r *recorder) mark(ctx context.Context, audio []float32) error {
	const message = "@MyShell"
	const block = 16000
	for part := 0; part < 2; part++ {
		start := 2 * part * block
		if start+block > len(audio) {
			break
		}
		bits := make([]float32, 32)
		for i := range bits {
			bits[i] = float32((message[part*4+i/8] >> uint(7-i%8)) & 1)
		}
		chunk := audio[start : start+block]
		marked, err := infer(ctx, r.watermark, tensor(chunk, 1, block), tensor(bits, 1, 32))
		if err != nil {
			return fmt.Errorf("WavMark: %w", err)
		}
		if len(marked) != len(chunk) {
			return errors.New("неверная длина блока WavMark")
		}
		copy(chunk, marked)
	}
	return nil
}
