package models

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"game-dubbing/internal/activity"
)

//go:embed omni_requirements.txt
var omniRequirements string

//go:embed omni_synth.py
var omniScript string

//go:embed omni_train.py
var omniTrainScript string

var ErrInaudible = errors.New("в дубле нет слышимого сигнала")

func synthesizeOmni(ctx context.Context, req cosyRequest, generate func(cosyRequest) error) error {
	const attempts = 3
	for i := range attempts {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		req.Seed = 14101 + i
		if i > 0 {
			activity.Retryf(ctx, "OmniVoice · предыдущий дубль неслышен · попытка %d/%d с seed=%d\n", i+1, attempts, req.Seed)
		}
		if err := generate(req); !errors.Is(err, ErrInaudible) {
			return err
		}
	}
	return fmt.Errorf("OmniVoice: %w после %d попыток", ErrInaudible, attempts)
}

var omniPython = speechPackage{
	repo:         "k2-fsa/OmniVoice",
	revision:     "3fc979d1cd72492cd679c5ac2611e0d7ac047ba1",
	requirements: omniRequirements,
	distribution: "omnivoice==0.2.1",
	imports:      "from omnivoice import OmniVoice; from omnivoice.data.processor import OmniVoiceSampleProcessor; from peft import get_peft_model; import onnxruntime, soundfile",
	modules:      "torch torchaudio omnivoice peft transformers accelerate pydub librosa soundfile onnxruntime",
	paths:        omniPaths,
	weights: []modelAsset{
		{"audio_tokenizer/config.json", "eefb20806f7104e77c9a5277c9df0f9bb8826b08eb1d4e8ab2b9829b6ef9fac1"},
		{"audio_tokenizer/model.safetensors", "fe7c5e8785e0a05833e1bfc3e002ec7f55af21e306b2e7154a448c1f54ccfb0d"},
		{"audio_tokenizer/preprocessor_config.json", "ae61eea88558608ee2fa86d2aec9fce8d99a5ff75d09cb7651ccce21ae1d9084"},
		{"chat_template.jinja", "a55ee1b1660128b7098723e0abcd92caa0788061051c62d51cbe87d9cf1974d8"},
		{"config.json", "5e359117e13b420c5e0c925d4aba650d624767131f1d1746928f8b850d5dc372"},
		{"model.safetensors", "730839316de585f4c8298ec0e1712efc10fb19c6fa4e36eb741cb8d51ebcf6aa"},
		{"tokenizer.json", "408f669b7e2b045fdf54201d815bd364e6667dbd845115da81239c40bc6dcfd1"},
		{"tokenizer_config.json", "49f78845596a82bf15c83673794bdf9f76f812b11f60ab6a2239d9be65b00676"},
	},
}

func omniPaths(ctx context.Context) (*CosyRuntime, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, "omnivoice")
	return &CosyRuntime{root: root, env: filepath.Join(root, "env-v1-"+strings.ToLower(DeviceFrom(ctx).Speech().String())), omni: true}, nil
}

func OmniStatus(ctx context.Context) (bool, bool)           { return omniPython.status(ctx) }
func PrepareOmni(ctx context.Context) (*CosyRuntime, error) { return omniPython.prepare(ctx) }
