package dub

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"

	"game-dubbing/internal/models"

	"game-dubbing/internal/activity"
	ort "github.com/yalue/onnxruntime_go"
)

var errPronunciation = errors.New("Vosk не смог произнести текст")

const voskModelDir = "vosk-model-tts-ru-0.9-multi"

type recorder struct {
	originalText                              string
	reference                                 string
	speaker                                   int
	initialized                               bool
	timingOnly                                bool
	startErr                                  error
	releaseCUDNN                              func()
	frontend                                  *voskText
	target                                    []float32
	bert, vosk, encoder, converter, watermark *ort.DynamicAdvancedSession
}

func (r *recorder) start(ctx context.Context, encoderOnly bool) error {
	activity.Action(ctx, "Загрузка моделей речи")
	var root string
	var err error
	if r.timingOnly {
		root, err = models.Vosk(ctx)
	} else {
		root, err = models.Speech(ctx, encoderOnly)
	}
	if err != nil {
		return err
	}
	if models.DeviceFrom(ctx) == models.GPU {
		r.releaseCUDNN, err = models.LoadCUDNN(root)
		if err != nil {
			return err
		}
	}
	ort.SetSharedLibraryPath(models.RuntimePath(ctx, root))
	if err := ort.InitializeEnvironment(); err != nil {
		return fmt.Errorf("загрузка ONNX Runtime: %w", err)
	}
	r.initialized = true
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return err
	}
	defer opts.Destroy()
	if err := opts.SetIntraOpNumThreads(5); err != nil {
		return err
	}
	if err := opts.SetGraphOptimizationLevel(ort.GraphOptimizationLevelEnableBasic); err != nil {
		return err
	}
	if models.DeviceFrom(ctx) == models.GPU {
		if err := enableCUDA(opts); err != nil {
			return fmt.Errorf("%w: не удалось включить ONNX Runtime CUDA для озвучки: %w", models.ErrDeviceUnavailable, err)
		}
		activity.Printf(ctx, "Модели речи · GPU (CUDA)\n")
	} else {
		activity.Printf(ctx, "Модели речи · CPU\n")
	}
	vdir := filepath.Join(root, voskModelDir)
	odir := filepath.Join(root, "openvoice-v2")
	if !r.timingOnly {
		r.encoder, err = ort.NewDynamicAdvancedSession(filepath.Join(odir, "tone_ref_encoder.onnx"), []string{"spec"}, []string{"tone_embedding"}, opts)
		if err != nil || encoderOnly {
			return err
		}
	}
	r.frontend, err = loadVoskText(vdir)
	if err != nil {
		return err
	}
	graphs := []struct {
		session **ort.DynamicAdvancedSession
		path    string
		inputs  []string
		output  string
	}{
		{&r.bert, filepath.Join(vdir, "bert", "model.onnx"), []string{"input_ids", "attention_mask", "token_type_ids"}, "logits"},
		{&r.vosk, filepath.Join(vdir, "model.onnx"), []string{"input", "input_lengths", "scales", "sid", "bert"}, "wav"},
	}
	for _, g := range graphs {
		if err := ctx.Err(); err != nil {
			return err
		}
		*g.session, err = ort.NewDynamicAdvancedSession(g.path, g.inputs, []string{g.output}, opts)
		if err != nil {
			return fmt.Errorf("загрузка %s: %w", g.path, err)
		}
	}
	if ctx.Err() != nil || r.timingOnly {
		return ctx.Err()
	}
	r.watermark, err = ort.NewDynamicAdvancedSession(filepath.Join(odir, "wavmark_embed.onnx"), []string{"audio", "bits"}, []string{"audio_marked"}, opts)
	if err != nil {
		return err
	}
	r.converter, err = openToneConverter(filepath.Join(odir, "tone_converter.onnx"), opts)
	return err
}

func enableCUDA(opts *ort.SessionOptions) error {
	cuda, err := ort.NewCUDAProviderOptions()
	if err != nil {
		return err
	}
	defer cuda.Destroy()
	if err := cuda.Update(map[string]string{
		"arena_extend_strategy":        "kSameAsRequested",
		"cudnn_conv_algo_search":       "HEURISTIC",
		"cudnn_conv_use_max_workspace": "0",
	}); err != nil {
		return err
	}
	return opts.AppendExecutionProviderCUDA(cuda)
}

func (r *recorder) close() {
	for _, session := range []*ort.DynamicAdvancedSession{r.watermark, r.converter, r.encoder, r.vosk, r.bert} {
		if session != nil {
			session.Destroy()
		}
	}
	if r.initialized {
		ort.DestroyEnvironment()
	}
	if r.releaseCUDNN != nil {
		r.releaseCUDNN()
	}
}

func (r *recorder) synthesize(ctx context.Context, text string) ([]float32, error) {
	activity.Action(ctx, "Vosk синтезирует речь")
	seq, err := r.frontend.encodeForSpeech(ctx, text)
	if err != nil {
		return nil, err
	}
	spoken := r.frontend.readingFor(text)
	accented, err := r.frontend.contextStress(ctx, spoken, r.originalText)
	if err != nil {
		return nil, err
	}
	if accented != spoken {
		seq, err = r.frontend.encode(accented)
		if err != nil {
			return nil, err
		}
	}
	n := int64(len(seq.tokens))
	mask := make([]int64, n)
	for i := range mask {
		mask[i] = 1
	}
	hidden, err := infer(ctx, r.bert, tensor(seq.tokens, 1, n), tensor(mask, 1, n), tensor(make([]int64, n), 1, n))
	if err != nil {
		return nil, fmt.Errorf("контекст Vosk: %w", err)
	}
	if len(hidden) != len(seq.tokens)*768 {
		return nil, errors.New("неверная размерность выхода BERT")
	}
	m := len(seq.anchors)
	emb := make([]float32, 768*m)
	for i, anchor := range seq.anchors {
		for j := 0; j < 768; j++ {
			emb[j*m+i] = hidden[anchor*768+j]
		}
	}
	count := int64(m)
	wave, err := infer(ctx, r.vosk, tensor(seq.features, 1, 5, count), tensor([]int64{count}, 1),
		tensor([]float32{0.8, 1, 0.25}, 3), tensor([]int64{int64(r.speaker)}, 1), tensor(emb, 1, 768, count))
	if err != nil {
		return nil, fmt.Errorf("синтез Vosk: %w", err)
	}
	// Исходный Vosk передаёт OpenVoice 16-битный PCM.
	for i, x := range wave {
		wave[i] = float32(int16(math.Trunc(32767*max(-1, min(1, float64(x)))))) / 32768
	}
	return wave, nil
}

func (r *recorder) ensureSpeech(ctx context.Context) error {
	if !r.initialized && r.startErr == nil {
		r.startErr = r.start(ctx, false)
	}
	return r.startErr
}

func (r *recorder) record(ctx context.Context, text, path string, voice []float32) error {
	if err := r.ensureSpeech(ctx); err != nil {
		return err
	}
	if r.target == nil {
		var err error
		r.target, err = r.characterVoice(ctx, r.reference)
		if err != nil {
			return err
		}
	}
	if voice == nil {
		var err error
		voice, err = r.synthesize(ctx, text)
		if err != nil {
			return err
		}
	} else {
		activity.Printf(ctx, "Использую сохранённую пробу Vosk\n")
	}
	activity.Action(ctx, "OpenVoice V2 переносит тембр")
	audio, err := r.convert(ctx, voice)
	if err != nil {
		return err
	}
	return writeVoice(ctx, path, audio)
}
