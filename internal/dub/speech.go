package dub

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"game-dubbing/internal/models"

	"game-dubbing/internal/activity"
	ort "github.com/yalue/onnxruntime_go"
)

var errPronunciation = errors.New("Vosk не смог произнести текст")

const voskModelDir = "vosk-model-tts-ru-0.9-multi"

type speechMode uint8

const (
	fullSpeech speechMode = iota
	timingOnly
	conversionOnly
)

type recorder struct {
	accent                                    *ruAccent
	encoderLimit                              uint64
	sessionRSSMiB                             uint64
	originalText                              string
	reference                                 string
	speaker                                   int
	initialized                               bool
	mode                                      speechMode
	startErr                                  error
	releaseCUDNN                              func()
	frontend                                  *voskText
	target                                    []float32
	bert, vosk, encoder, converter, watermark *ort.DynamicAdvancedSession
}

// Для каждого графа задаём минимум под веса и долю остатка под промежуточные тензоры.
type speechGraph struct {
	session      **ort.DynamicAdvancedSession
	path         string
	inputs       []string
	output       string
	base, weight uint64
}

func (r *recorder) graphs(root string, encoderOnly bool) []speechGraph {
	vdir := filepath.Join(root, voskModelDir)
	odir := filepath.Join(root, "openvoice-v2")
	var graphs []speechGraph
	if r.mode != timingOnly {
		graphs = append(graphs, speechGraph{&r.encoder, filepath.Join(odir, "tone_ref_encoder.onnx"), []string{"spec"}, "tone_embedding", 16 * mib, 1})
	}
	if !encoderOnly && r.mode != conversionOnly {
		graphs = append(graphs,
			speechGraph{&r.bert, filepath.Join(vdir, "bert", "model.onnx"), []string{"input_ids", "attention_mask", "token_type_ids"}, "logits", 640 * mib, 2},
			speechGraph{&r.vosk, filepath.Join(vdir, "model.onnx"), []string{"input", "input_lengths", "scales", "sid", "bert"}, "wav", 200 * mib, 4},
		)
	}
	if !encoderOnly && r.mode != timingOnly {
		graphs = append(graphs,
			speechGraph{&r.watermark, filepath.Join(odir, "wavmark_embed.onnx"), []string{"audio", "bits"}, "audio_marked", 48 * mib, 2},
			speechGraph{&r.converter, filepath.Join(odir, "tone_converter.onnx"), nil, "", 160 * mib, 5},
		)
	}
	return graphs
}

func (r *recorder) start(ctx context.Context, encoderOnly bool, encoderMinimum uint64) error {
	activity.Action(ctx, "Загрузка моделей речи")
	var root string
	var err error
	switch r.mode {
	case conversionOnly:
		root, err = models.OpenVoice(ctx)
	case timingOnly:
		root, err = models.Vosk(ctx)
	default:
		root, err = models.Speech(ctx, encoderOnly)
	}
	if err != nil {
		return err
	}
	graphs := r.graphs(root, encoderOnly)
	if !encoderOnly && r.mode != conversionOnly && r.frontend == nil {
		r.frontend, err = loadSpeechText(ctx, root)
		if err != nil {
			return err
		}
	}
	gpu := models.DeviceFrom(ctx) == models.GPU
	var extra, weights uint64
	if gpu {
		// Контекст CUDA и служебные буферы библиотек находятся вне арен.
		minimum := uint64(448 * mib)
		for i := range graphs {
			g := &graphs[i]
			if g.session == &r.encoder {
				g.base = max(g.base, encoderMinimum)
			}
			minimum += g.base
			weights += g.weight
		}
		budget, err := speechBudget(ctx, minimum, 768*mib, "Загрузка моделей речи")
		if err != nil {
			return err
		}
		extra = budget - minimum
		if g, ok := ctx.Value(vramKey{}).(*vramGuard); ok {
			g.speech = r
		}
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
	activity.Printf(ctx, "Модели речи · %s\n", models.DeviceFrom(ctx).Speech())
	for _, g := range graphs {
		if err := ctx.Err(); err != nil {
			return err
		}
		var limit uint64
		if gpu {
			limit = g.base + extra/weights*g.weight
			if g.session == &r.encoder {
				r.encoderLimit = limit
			}
			activity.Log(ctx, "Лимит арены CUDA", "граф", filepath.Base(g.path), "лимит_байт", limit)
		}
		opts, err := speechOptions(limit)
		if err != nil {
			return err
		}
		if g.session == &r.converter {
			*g.session, err = openToneConverter(g.path, opts)
		} else {
			*g.session, err = ort.NewDynamicAdvancedSession(g.path, g.inputs, []string{g.output}, opts)
		}
		opts.Destroy()
		if err != nil {
			return fmt.Errorf("загрузка %s: %w", g.path, speechMemoryError(ctx, err))
		}
	}
	if gpu {
		r.sessionRSSMiB = processRSSMiB()
	}
	return nil
}

// Длинная серия реплик разной формы накапливает рабочие буферы нативных моделей.
// Между репликами сессии можно закрыть без потери словаря, тембра и готовой пробы Vosk.
func (r *recorder) releaseGrowingSessions(ctx context.Context) {
	if !r.initialized || r.sessionRSSMiB == 0 {
		return
	}
	rss := processRSSMiB()
	if rss < r.sessionRSSMiB+1024 {
		return
	}
	activity.Printf(ctx, "Освобождаю рабочие буферы моделей · ОЗУ процесса %d МиБ\n", rss)
	trimNativeMemory()
	if processRSSMiB() >= r.sessionRSSMiB+512 {
		r.close()
	}
	activity.Log(ctx, "Освобождение рабочих буферов", "rss_до_миб", rss, "rss_после_миб", processRSSMiB(), "сессии_закрыты", !r.initialized)
}

func speechOptions(limit uint64) (*ort.SessionOptions, error) {
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	err = opts.SetIntraOpNumThreads(5)
	if err == nil {
		err = opts.SetGraphOptimizationLevel(ort.GraphOptimizationLevelEnableBasic)
	}
	if err == nil && limit > 0 {
		err = enableCUDA(opts, limit)
	}
	if err != nil {
		opts.Destroy()
		return nil, err
	}
	return opts, nil
}

func enableCUDA(opts *ort.SessionOptions, limit uint64) error {
	cuda, err := ort.NewCUDAProviderOptions()
	if err != nil {
		return err
	}
	defer cuda.Destroy()
	if err := cuda.Update(map[string]string{
		"gpu_mem_limit":                strconv.FormatUint(limit, 10),
		"arena_extend_strategy":        "kSameAsRequested",
		"cudnn_conv_algo_search":       "DEFAULT",
		"cudnn_conv_use_max_workspace": "0",
	}); err != nil {
		return err
	}
	if err := opts.AppendExecutionProviderCUDA(cuda); err != nil {
		return fmt.Errorf("%w: не удалось включить ONNX Runtime CUDA: %w", models.ErrDeviceUnavailable, err)
	}
	return nil
}

var arenaMessage = regexp.MustCompile(`Available memory of ([0-9]+) is smaller than requested bytes of ([0-9]+)`)

type arenaShortfall struct {
	cause                error
	available, requested uint64
}

func (e *arenaShortfall) Error() string {
	return fmt.Sprintf("%s: в арене CUDA доступно %s, для одного тензора нужно %s: %v", errVRAM, readableSize(e.available), readableSize(e.requested), e.cause)
}
func (e *arenaShortfall) Unwrap() []error { return []error{errVRAM, e.cause} }

func speechMemoryError(ctx context.Context, err error) error {
	if models.DeviceFrom(ctx) == models.GPU {
		if m := arenaMessage.FindStringSubmatch(err.Error()); m != nil && strings.Contains(err.Error(), "BFCArena") {
			free, e1 := strconv.ParseUint(m[1], 10, 64)
			want, e2 := strconv.ParseUint(m[2], 10, 64)
			if e1 == nil && e2 == nil && want > free {
				return &arenaShortfall{err, free, want}
			}
		}
		text := strings.ToLower(err.Error())
		if strings.Contains(text, "failed to allocate memory") || strings.Contains(text, "out of memory") || strings.Contains(text, "cudaerrormemoryallocation") {
			return fmt.Errorf("%w: модели речи не поместились в бюджет GPU. Освободите видеопамять или продолжите на CPU: %w", errVRAM, err)
		}
	}
	return err
}

func (r *recorder) close() {
	if r.accent != nil {
		r.accent.session.Destroy()
		r.accent = nil
	}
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
		r.releaseCUDNN = nil
		trimNativeMemory()
	}
	r.sessionRSSMiB = 0
	r.watermark, r.converter, r.encoder, r.vosk, r.bert = nil, nil, nil, nil, nil
	r.initialized = false
}

func (r *recorder) synthesize(ctx context.Context, text string) ([]float32, error) {
	activity.Action(ctx, "Vosk синтезирует речь")
	seq, err := r.frontend.encodeForSpeech(ctx, text)
	if err != nil {
		return nil, err
	}
	spoken := r.frontend.readingFor(text)
	if err := r.ensureSpeech(ctx); err != nil {
		return nil, err
	}
	accented, err := r.frontend.markStress(ctx, spoken, r.chooseStress)
	if err != nil {
		return nil, err
	}
	if accented != spoken {
		if r.frontend.readings == nil {
			r.frontend.readings = map[string]string{}
		}
		r.frontend.readings[text] = accented
		seq, err = r.frontend.encode(accented)
		if err != nil {
			return nil, err
		}
	}
	if _, err := speechBudget(ctx, 128*mib, 0, "Синтез Vosk"); err != nil {
		return nil, err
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
		r.startErr = r.start(ctx, false, 0)
	}
	return r.startErr
}

func (r *recorder) record(ctx context.Context, text, path string, voice []float32) error {
	if err := r.ensureSpeech(ctx); err != nil {
		return err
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
	return r.transfer(ctx, path, voice)
}

func (r *recorder) transfer(ctx context.Context, path string, voice []float32) error {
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
	activity.Action(ctx, "OpenVoice V2 переносит тембр")
	if _, err := speechBudget(ctx, 128*mib, 0, "Перенос тембра OpenVoice"); err != nil {
		return err
	}
	audio, err := r.convert(ctx, voice)
	if err != nil {
		return err
	}
	return writeVoice(ctx, path, audio)
}
