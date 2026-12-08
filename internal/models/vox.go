package models

import (
	"context"
	_ "embed"
	"os"
	"os/exec"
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

func (c *CosyRuntime) voxEnvReady(ctx context.Context) bool {
	marker, err := os.ReadFile(filepath.Join(c.env, "ready"))
	if err != nil || string(marker) != voxRequirements+voxPackage {
		return false
	}
	return exec.CommandContext(ctx, filepath.Join(c.env, "bin/python"), "-I", "-c", "import importlib.util as u,sys; sys.exit(not all(u.find_spec(n) for n in ('torch','torchaudio','voxcpm','onnxruntime','transformers','pydantic','accelerate','librosa','soundfile')))").Run() == nil
}

func VoxStatus(ctx context.Context) (bool, bool) {
	c, err := voxPaths(ctx)
	if err != nil {
		return false, false
	}
	ready := c.voxEnvReady(ctx)
	for _, a := range voxWeights {
		if !modelWeightReady(ctx, filepath.Join(c.root, "weights", a.name), a.hash) {
			return ready, false
		}
	}
	return ready, true
}

func (c *CosyRuntime) installVoxEnv(ctx context.Context) error {
	if c.voxEnvReady(ctx) {
		return nil
	}
	return installModelDir(ctx, c.env, func(tmp string) error {
		if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
			return err
		}
		py := filepath.Join(tmp, "bin/python")
		req := filepath.Join(tmp, "requirements.txt")
		if err := os.WriteFile(req, []byte(voxRequirements), 0600); err != nil {
			return err
		}
		backend := "cpu"
		if DeviceFrom(ctx).Speech() == GPU {
			backend = "cu128"
		}
		if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--torch-backend", backend, "-r", req); err != nil {
			return err
		}
		// Для локального синтеза и обучения веб-интерфейс и шумоподавитель не нужны.
		if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--no-deps", voxPackage); err != nil {
			return err
		}
		if err := modelCommand(ctx, c.vars(), py, "-c", voxImports); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(tmp, "ready"), []byte(voxRequirements+voxPackage), 0600)
	})
}

func PrepareVox(ctx context.Context) (*CosyRuntime, error) {
	c, err := voxPaths(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := lockModelInstall(ctx, c.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := c.installVoxEnv(ctx); err != nil {
		return nil, err
	}
	dir := filepath.Join(c.root, "weights")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	hub := os.Getenv("HF_HUB_CACHE")
	if hub == "" {
		home := os.Getenv("HF_HOME")
		if home == "" {
			cache, _ := os.UserCacheDir()
			home = filepath.Join(cache, "huggingface")
		}
		hub = filepath.Join(home, "hub")
	}
	snapshot := filepath.Join(hub, "models--openbmb--VoxCPM2", "snapshots", voxRevision)
	for _, a := range voxWeights {
		path := filepath.Join(dir, a.name)
		if modelWeightReady(ctx, path, a.hash) {
			continue
		}
		if original, err := filepath.EvalSymlinks(filepath.Join(snapshot, a.name)); err == nil && modelWeightReady(ctx, original, a.hash) && os.Link(original, path) == nil {
			continue
		}
		if err := prepare(ctx, dir, bundle{"https://huggingface.co/openbmb/VoxCPM2/resolve/" + voxRevision + "/" + a.name, []artifact{{a.name, "", a.hash}}}); err != nil {
			return nil, err
		}
	}
	return c, nil
}
