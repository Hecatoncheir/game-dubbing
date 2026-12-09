package models

import (
	"context"
	_ "embed"
	"path/filepath"
	"strings"
)

const voxRevision = "7936080b41163874f38610f46f438e2c0757f9fd"
const voxPackage = "voxcpm==2.0.3"
const voxImports = "from voxcpm import VoxCPM; from accelerate import init_empty_weights; from torchaudio.compliance.kaldi import fbank; import scipy, soundfile, onnxruntime"

var voxWeights = []modelAsset{
	{"config.json", "405f0dcd92f7feba6011ed4eac5c8d4f74cba9712f07fd5cfa3063bbdd95402c"},
	{"tokenizer.json", "f8984687e4a92a3503d521396d454b7d68e9fdaab2a0288eb3536c7c1aa4bc20"},
	{"tokenizer_config.json", "e78a3ebb48a0b9437efd1823b6b726c823da89e49dd8bcc90c02419d9baa772b"},
	{"special_tokens_map.json", "068594063e37662c02b21acf42ebb334ef6a74fb810e68a2368f88f08351de76"},
	{"audiovae.pth", "94b5d51e107e0507d4acc976cfdadb64edd6fd06d1f751dadbf2fd1594274bf1"},
	{"model.safetensors", "f7f964cfa9da23653baec6e6f7750719977ad944ed9f95fe52fe3a620506891d"},
}

//go:embed vox_requirements.txt
var voxRequirements string

//go:embed vox_synth.py
var voxScript string

//go:embed vox_train.py
var voxTrainScript string

func voxPaths(ctx context.Context) (*CosyRuntime, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, "voxcpm2")
	return &CosyRuntime{root: root, env: filepath.Join(root, "env-v1-"+strings.ToLower(DeviceFrom(ctx).Speech().String())), vox: true}, nil
}

var voxPython = speechPackage{
	repo:         "openbmb/VoxCPM2",
	revision:     voxRevision,
	requirements: voxRequirements,
	distribution: voxPackage,
	imports:      voxImports,
	modules:      "torch torchaudio voxcpm onnxruntime transformers pydantic accelerate librosa soundfile",
	weights:      voxWeights,
	paths:        voxPaths,
}

func VoxStatus(ctx context.Context) (bool, bool)           { return voxPython.status(ctx) }
func PrepareVox(ctx context.Context) (*CosyRuntime, error) { return voxPython.prepare(ctx) }
