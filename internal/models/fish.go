package models

import (
	"context"
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed fish_requirements.txt
var fishRequirements string

//go:embed fish_synth.py
var fishScript string

//go:embed fish_train.py
var fishTrainScript string

const fishRepository = "https://huggingface.co/fishaudio/s2-pro/resolve/1de9996b6be38b745688de084d87a5633f714e4e/"
const fishSource = "https://codeload.github.com/fishaudio/fish-speech/tar.gz/3578e4e7099ee85464756dab27a3af86b5a21331"
const fishSourceHash = "ff71da40f5ed822540833fc12fb4a2f46a932636ad6fea2c323f01eb375b3a90"

var fishWeights = []modelAsset{
	{"chat_template.jinja", "87a2728cb8dc9fe424d624542f6060ec05a1d285ebbec578bb078900e33396b5"},
	{"codec.pth", "74fc41c5a7151c6f350af8bd7e5d6e3accfcc7f3dfbfac23afd35af07052bb2f"},
	{"config.json", "261b519a2a9576710fc8533a77297fae007f0e7b3aa28a217f8352b7f32fe993"},
	{"model-00001-of-00002.safetensors", "c4218e8ac93be83b35eee30b4f94cb2e9b5ecff40f3e21611438d2f4f8804aad"},
	{"model-00002-of-00002.safetensors", "76738d23465deaac431433232c0762908cc99a6eddc3d49f67307d92680827be"},
	{"model.safetensors.index.json", "c8cb9974d3d17663a95dba1d6c3ea531fc42d377c0dff946f3a01a0ec48d45a3"},
	{"special_tokens_map.json", "c2ff18fde6e43b7408435bc8ed079af74531befba549358a97cbc59ce606bc6b"},
	{"tokenizer.json", "f24e08099d45a8adf3f52f5f0b03276e433bb9d689bb15fcbcc48ce58744588b"},
	{"tokenizer_config.json", "b8d149343ae425b0da67e6708686aceb51be7815d9792f265fc12ff04d5e9856"},
}

func fishPaths(ctx context.Context) (*CosyRuntime, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, "fish-s2-pro")
	return &CosyRuntime{root: root, env: filepath.Join(root, "env-v1-"+strings.ToLower(DeviceFrom(ctx).Speech().String())), fish: true}, nil
}

func (c *CosyRuntime) fishEnvReady(ctx context.Context) bool {
	marker, err := os.ReadFile(filepath.Join(c.env, "ready"))
	if err != nil || string(marker) != fishRequirements+fishSourceHash || !isFile(filepath.Join(c.root, "source", "fish_speech", "models", "text2semantic", "inference.py")) {
		return false
	}
	cmd := exec.CommandContext(ctx, filepath.Join(c.env, "bin/python"), "-I", "-c", "import importlib.util as u,sys; sys.exit(not all(u.find_spec(n) for n in ('torch','torchaudio','bitsandbytes','dac','onnxruntime','transformers','safetensors','loralib')))")
	return cmd.Run() == nil
}

func FishStatus(ctx context.Context) (bool, bool) {
	c, err := fishPaths(ctx)
	if err != nil {
		return false, false
	}
	ready := c.fishEnvReady(ctx)
	for _, a := range fishWeights {
		if !modelWeightReady(ctx, filepath.Join(c.root, "weights", a.name), a.hash) {
			return ready, false
		}
	}
	return ready, true
}

func PrepareFish(ctx context.Context) (*CosyRuntime, error) {
	c, err := fishPaths(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := lockModelInstall(ctx, c.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	source := filepath.Join(c.root, "source")
	if !isFile(filepath.Join(source, "fish_speech", "models", "text2semantic", "inference.py")) {
		if err := prepare(ctx, c.root, bundle{fishSource, []artifact{{"source.tar.gz", "", fishSourceHash}}}); err != nil {
			return nil, err
		}
		if err := installModelDir(ctx, source, func(tmp string) error {
			return modelCommand(ctx, nil, "tar", "-xzf", filepath.Join(c.root, "source.tar.gz"), "-C", tmp, "--strip-components=1", "--no-same-owner")
		}); err != nil {
			return nil, err
		}
	}
	if !c.fishEnvReady(ctx) {
		err = installModelDir(ctx, c.env, func(tmp string) error {
			if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
				return err
			}
			py, req := filepath.Join(tmp, "bin/python"), filepath.Join(tmp, "requirements.txt")
			if err := os.WriteFile(req, []byte(fishRequirements), 0600); err != nil {
				return err
			}
			backend := "cpu"
			if DeviceFrom(ctx).Speech() == GPU {
				backend = "cu128"
			}
			if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--torch-backend", backend, "-r", req); err != nil {
				return err
			}
			if err := modelCommand(ctx, c.vars(), py, "-c", "from fish_speech.models.text2semantic import inference; from fish_speech.models.dac.modded_dac import DAC; from fish_speech.models.dac import rvq; import onnxruntime"); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(tmp, "ready"), []byte(fishRequirements+fishSourceHash), 0600)
		})
		if err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(c.root, "weights")
	for _, a := range fishWeights {
		if !modelWeightReady(ctx, filepath.Join(dir, a.name), a.hash) {
			if err := prepare(ctx, dir, bundle{fishRepository + a.name, []artifact{{a.name, "", a.hash}}}); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}
