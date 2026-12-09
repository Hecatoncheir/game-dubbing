package models

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/platform"
)

const qwenRoot = "qwen3-tts-0.6b"
const ggufURL = "https://huggingface.co/Flexan/Qwen-Qwen3-TTS-12Hz-0.6B-Base-GGUF-llama.cpp/resolve/7b30e84e243949b184417f9abe017fb7d9360dce/"
const weightsURL = "https://huggingface.co/Qwen/Qwen3-TTS-12Hz-0.6B-Base/resolve/5d83992436eae1d760afd27aff78a71d676296fc/"
const sourceArchive = "qwen-source-022e286.tar.gz"
const sourceSHA = "c7129dc1399dac840ccd99ef62ebef82849378b9a5486f553b1264e59e1012e1"
const sourceURL = "https://codeload.github.com/QwenLM/Qwen3-TTS/tar.gz/022e286b98fbec7e1e916cb940cdf532cd9f488e"

type modelAsset struct{ name, hash string }

var ggufAssets = []modelAsset{
	{"Qwen3-TTS-12Hz-0.6B-Base.bf16.gguf", "e4833fb7d3fd58780950d828de59e2b59085536b7d409bb892f0483bb03f981d"},
	{"mmproj-Qwen3-TTS-12Hz-0.6B-Base.bf16.gguf", "4f6ae135c484693bfabd7270b55be751ddf5b65e438f285f74822419b9520a71"},
}
var trainingAssets = []modelAsset{
	{"config.json", "2e714c787c8edb98b05432685cddb634add2de4d4e645f653d68251ef72ba011"},
	{"generation_config.json", "f1b90b4513f3b34c62851049e2492d7b4c5940daf1276f89c82b8ef04127f3aa"},
	{"merges.txt", "599bab54075088774b1733fde865d5bd747cbcc7a547c5bc12610e874e26f5e3"},
	{"model.safetensors", "180b3b10eb1c9f1b4db7806d5475bae3071c0243c299d49926bab1da3b6946f6"},
	{"preprocessor_config.json", "efdde1022ea9d76928bf7a9cd53139138f5ba2e466e837f08f6105ab1af1c119"},
	{"speech_tokenizer/config.json", "ee65bb901c876664ab8707c487157aa1a6ee57c65969b28fb5ec9dc211e68167"},
	{"speech_tokenizer/configuration.json", "6bc26d64eb5024b4d1dab5a52371958b429256d6c9d59787f1f5294a54e0cebd"},
	{"speech_tokenizer/model.safetensors", "836b7b357f5ea43e889936a3709af68dfe3751881acefe4ecf0dbd30ba571258"},
	{"speech_tokenizer/preprocessor_config.json", "fcb3805e597e786d4067706e602f6688524640f8d3396790e2e09b5942fcbdfb"},
	{"tokenizer_config.json", "dc3c31c3bdaedd5016382bb3cbe07323026775ad51f5a4fb564505992ae4a670"},
	{"vocab.json", "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910"},
}

//go:embed qwen_train.py
var trainingScript string

func qwenDir() (string, error) {
	root, err := cacheDir()
	return filepath.Join(root, qwenRoot), err
}

func qwenFiles(ctx context.Context, dir, url string, files []modelAsset) error {
	for _, f := range files {
		if err := prepare(ctx, dir, bundle{url + f.name, []artifact{{f.name, "", f.hash}}}); err != nil {
			return err
		}
	}
	return nil
}

func qwenArchive(ctx context.Context, dir, url, name, sha string) error {
	root, err := qwenDir()
	if err != nil {
		return err
	}
	if err := prepare(ctx, root, bundle{url, []artifact{{name, "", sha}}}); err != nil {
		return err
	}
	return modelCommand(ctx, nil, "tar", "-xzf", filepath.Join(root, name), "-C", dir, "--strip-components=1", "--no-same-owner")
}

// Готовый каталог появляется только после полной установки. При параллельной
// установке из другого профиля можно использовать уже опубликованный комплект.
func qwenComponent(ctx context.Context, dir, entry string, build func(string) error) error {
	target := filepath.Join(dir, entry)
	if isFile(target) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err = build(tmp); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if !isFile(filepath.Join(tmp, entry)) {
		return fmt.Errorf("при установке не найден %s", entry)
	}
	if err = os.Rename(tmp, dir); err != nil && !isFile(target) {
		return err
	}
	return nil
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func modelCommand(ctx context.Context, env []string, name string, args ...string) error {
	return runModelCommand(ctx, activity.Stderr(ctx), env, name, args...)
}

func runModelCommand(ctx context.Context, output io.Writer, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = output
	cmd.Stderr = cmd.Stdout
	platform.CommandGroup(cmd, false)
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return nil
}

func runtimeArchive(d Device) (name, sha string) {
	if d.Speech() == GPU {
		return "llama-b13024-bin-ubuntu-cuda-13.5-x64", "bcb6c1956abc15b694744899d4e93e710612b306618e8a6003cc7eb2df7a7524"
	}
	return "llama-b13024-bin-ubuntu-x64", "a0a13d30a81bd6ed7d801f11567c6768a4b91eed237ea513b6cebabbf3520a46"
}

type QwenRuntime struct {
	binary, model, projector string
	gpu                      bool
}

func PrepareQwen(ctx context.Context) (*QwenRuntime, error) {
	root, err := qwenDir()
	if err != nil {
		return nil, err
	}
	name, sha := runtimeArchive(DeviceFrom(ctx))
	dir := filepath.Join(root, name)
	err = qwenComponent(ctx, dir, "llama-tts", func(tmp string) error {
		archive := name + ".tar.gz"
		return qwenArchive(ctx, tmp, "https://github.com/ggml-org/llama.cpp/releases/download/b13024/"+archive, archive, sha)
	})
	if err != nil {
		return nil, err
	}
	if err = qwenFiles(ctx, root, ggufURL, ggufAssets); err != nil {
		return nil, err
	}
	return &QwenRuntime{filepath.Join(dir, "llama-tts"), filepath.Join(root, ggufAssets[0].name), filepath.Join(root, ggufAssets[1].name), DeviceFrom(ctx).Speech() == GPU}, nil
}

func (q *QwenRuntime) Synthesize(ctx context.Context, ref, text, adapter, out string, frames, seed int) error {
	args := []string{"-m", q.model, "--mmproj", q.projector, "--tts-speaker-file", ref, "--tts-lang", "ru", "--seed", strconv.Itoa(seed), "-t", "4", "-c", "2048", "-n", strconv.Itoa(frames), "-p", text, "-o", out}
	if q.gpu {
		args = append(args, "-ngl", "all")
	} else {
		args = append(args, "-ngl", "0", "--device", "none", "--no-mmproj-offload")
	}
	if adapter != "" {
		args = append(args, "--lora-scaled", adapter+":0.30")
	}
	libs := filepath.Dir(q.binary) + ":/opt/cuda/lib64"
	if prev := os.Getenv("LD_LIBRARY_PATH"); prev != "" {
		libs += ":" + prev
	}
	return RunInference(ctx, "Qwen3-TTS", speechTimeout(text), func(call context.Context) error {
		return modelCommand(call, []string{"LD_LIBRARY_PATH=" + libs}, q.binary, args...)
	})
}

func TrainingGPU(ctx context.Context) bool {
	switch DeviceFrom(ctx) {
	case GPU:
		return true
	case CPU:
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "-L").Output()
	return err == nil && strings.Contains(string(out), "GPU 0:")
}

func trainingEnv(ctx context.Context, root string) string {
	name := "train-v1-cpu"
	if TrainingGPU(ctx) {
		name = "train-v1-cu128"
	}
	return filepath.Join(root, name)
}

func QwenStatus(ctx context.Context) (synth, train bool) {
	name, _ := runtimeArchive(DeviceFrom(ctx))
	root, err := qwenDir()
	if err != nil {
		return false, false
	}
	ready := func(dir string, files []modelAsset) bool {
		for _, f := range files {
			if !isFile(filepath.Join(dir, f.name)) {
				return false
			}
		}
		return true
	}
	return isFile(filepath.Join(root, name, "llama-tts")) && ready(root, ggufAssets),
		isFile(filepath.Join(trainingEnv(ctx, root), "bin/python")) && isFile(filepath.Join(root, "source", "finetuning/dataset.py")) && ready(filepath.Join(root, "weights"), trainingAssets)
}

type QwenTrainer struct{ python, source, weights string }

func prepareQwenPython(ctx context.Context, root string) error {
	src := filepath.Join(root, "source")
	if err := qwenComponent(ctx, src, "finetuning/dataset.py", func(tmp string) error { return qwenArchive(ctx, tmp, sourceURL, sourceArchive, sourceSHA) }); err != nil {
		return err
	}
	dir := trainingEnv(ctx, root)
	return qwenComponent(ctx, dir, "bin/python", func(tmp string) error {
		if _, err := exec.LookPath("uv"); err != nil {
			return errors.New("для обучения LoRA установите uv через проверку окружения")
		}
		if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
			return err
		}
		args := []string{"pip", "install", "--python", filepath.Join(tmp, "bin/python"), "torch==2.8.0", "torchaudio==2.8.0", "peft==0.18.1", "transformers==4.57.3", "accelerate==1.12.0", "gguf==0.19.0", "numpy<2.4", "librosa>=0.11,<0.12", "soundfile", "sox", "einops", "onnxruntime"}
		if TrainingGPU(ctx) {
			args = append(args, "--torch-backend", "cu128")
		} else {
			args = append(args, "--torch-backend", "cpu")
		}
		return modelCommand(ctx, nil, "uv", args...)
	})
}

func PrepareQwenTrainer(ctx context.Context) (*QwenTrainer, error) {
	root, err := qwenDir()
	if err != nil {
		return nil, err
	}
	if err := prepareQwenPython(ctx, root); err != nil {
		return nil, err
	}
	weights := filepath.Join(root, "weights")
	if err = qwenFiles(ctx, weights, weightsURL, trainingAssets); err != nil {
		return nil, err
	}
	return &QwenTrainer{filepath.Join(trainingEnv(ctx, root), "bin/python"), filepath.Join(root, "source"), weights}, nil
}

func (t *QwenTrainer) Train(ctx context.Context, manifest, out string, budget uint64) error {
	env := []string{"PYTHONPATH=" + t.source + ":" + filepath.Join(t.source, "finetuning"), "PYTHONNOUSERSITE=1", "HF_HUB_OFFLINE=1", "TOKENIZERS_PARALLELISM=false", "OMP_NUM_THREADS=3", "OPENBLAS_NUM_THREADS=2"}
	output := activity.Stderr(ctx)
	if activity.Enabled(ctx) {
		display := &qwenTrainingOutput{ctx: ctx}
		defer display.flush()
		output = display
	}
	return runModelCommand(ctx, output, env, t.python, "-u", "-c", trainingScript, t.weights, manifest, out, strconv.FormatUint(budget, 10))
}
