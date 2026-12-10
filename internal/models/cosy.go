package models

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"game-dubbing/internal/activity"
)

const cosyURL = "https://huggingface.co/FunAudioLLM/Fun-CosyVoice3-0.5B-2512/resolve/29e01c4e8d000f4bcd70751be16fa94bf3d85a18/"

var cosyWeights = []modelAsset{
	{"CosyVoice-BlankEN/config.json", "168aa1bd401abc3bc262ba15ba4e499627a8b4e006e9d050b47c22de20660185"},
	{"CosyVoice-BlankEN/generation_config.json", "e558847a8b4402616f1273797b015104dc266fe4b520056fca88823ba8f8ebe6"},
	{"CosyVoice-BlankEN/merges.txt", "ac8ff86a72bee70828fbc1119bc4398c6f3a9a6e490d7b0dbe917be025478bd0"},
	{"CosyVoice-BlankEN/model.safetensors", "130282af0dfa9fe5840737cc49a0d339d06075f83c5a315c3372c9a0740d0b96"},
	{"CosyVoice-BlankEN/tokenizer_config.json", "482bd979881423375ca5414e4e0d94cd7c5349dbb17fffd46b4d36d71e62a1bc"},
	{"CosyVoice-BlankEN/vocab.json", "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910"},
	{"campplus.onnx", speakerHash},
	{"cosyvoice3.yaml", "f5a6b2c6f05139d0f18861a1fe506f751e787026b77c05f7e8fef9f8a4405965"},
	{"flow.pt", "a6fab32a7825e5b0bc855ddd948f8db9370b0a786fbc249caa4595e95b608e4b"},
	{"hift.pt", "b279d7641eb97ae55b3b540cfba4f953c26492a2df758328a89a4d007ab87a65"},
	{"llm.pt", "69f43bd545131c30e98947fb360ea8b4dc9916d8e83dded7757c7ea4f5a24970"},
	{"speech_tokenizer_v3.onnx", "23236a74175dbdda47afc66dbadd5bcb41303c467a57c261cb8539ad9db9208d"},
}

var cosySources = []struct{ dir, entry, url, sha string }{
	{"source", "cosyvoice/cli/cosyvoice.py", "https://codeload.github.com/FunAudioLLM/CosyVoice/tar.gz/074ca6dc9e80a2f424f1f74b48bdd7d3fea531cc", "10c587f0853db27667a64a0a2dc0788b1c782cdab223682691db78702082a550"},
	{"matcha", "matcha/models/components/flow_matching.py", "https://codeload.github.com/shivammehta25/Matcha-TTS/tar.gz/dd9105b34bf2be2230f4aa1e4769fb586a3c824e", "59c43afae79110e4057eaa43f45b5558b556435da8fc85eab83f0c819ba3358d"},
}

//go:embed cosy_synth.py
var cosyScript string

//go:embed cosy_requirements.txt
var cosyRequirements string

type CosyRuntime struct {
	root, env       string
	vox, fish, omni bool
	speroSource     string
	runner          *cosyWorker
}

func cosyPaths(ctx context.Context) (*CosyRuntime, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, "cosyvoice3-0.5b-2512")
	return &CosyRuntime{root: root, env: filepath.Join(root, "env-v1-"+strings.ToLower(DeviceFrom(ctx).Speech().String()))}, nil
}

func (c *CosyRuntime) name() string {
	if c.omni {
		return "OmniVoice"
	}
	if c.speroSource != "" {
		return "Spero-1"
	}
	if c.fish {
		return "Fish Audio S2 Pro"
	}
	if c.vox {
		return "VoxCPM2"
	}
	return "CosyVoice 3"
}

func (c *CosyRuntime) script(train bool) string {
	if c.omni {
		if train {
			return omniScript + "\n" + omniTrainScript
		}
		return omniScript
	}
	if c.speroSource != "" {
		if train {
			return speroScript + "\n" + speroTrainScript
		}
		return speroScript
	}
	if c.fish {
		if train {
			return fishScript + "\n" + fishTrainScript
		}
		return fishScript
	}
	if !c.vox {
		return cosyScript
	}
	if train {
		return voxScript + "\n" + voxTrainScript
	}
	return voxScript
}

func (c *CosyRuntime) vars() []string {
	source := filepath.Join(c.root, "source")
	switch {
	case c.speroSource != "":
		source = strings.Join([]string{c.speroSource, filepath.Join(c.speroSource, "finetuning")}, string(os.PathListSeparator))
	case c.vox || c.omni:
		source = ""
	case !c.fish:
		source += string(os.PathListSeparator) + filepath.Join(c.root, "matcha")
	}
	env := []string{
		"PYTHONPATH=" + source, "PYTHONNOUSERSITE=1", "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1",
		"TOKENIZERS_PARALLELISM=false", "OMP_NUM_THREADS=3", "MKL_NUM_THREADS=3", "OPENBLAS_NUM_THREADS=2",
	}
	if c.speroSource != "" {
		env = append(env, "SPERO_BASE="+filepath.Join(filepath.Dir(c.root), speroBaseRevision))
	}
	return env
}

const cosyImports = "from peft import inject_adapter_in_model; from cosyvoice.cli.cosyvoice import AutoModel; from cosyvoice.dataset import processor; from cosyvoice.flow import flow_matching; from cosyvoice.hifigan import generator"

func (c *CosyRuntime) envReady(ctx context.Context) bool {
	marker, err := os.ReadFile(filepath.Join(c.env, "ready"))
	if err != nil || string(marker) != cosyRequirements {
		return false
	}
	// Проверяем интерпретатор и ключевые пакеты, в том числе при ручном удалении кеша.
	cmd := exec.CommandContext(ctx, filepath.Join(c.env, "bin/python"), "-c", "import importlib.util as u,sys; sys.exit(not all(u.find_spec(n) for n in ('torch','torchaudio','onnxruntime','transformers','hyperpyyaml','whisper','pyarrow','soundfile','pyworld','modelscope','lightning','diffusers','librosa','peft')))")
	cmd.Env = append(os.Environ(), c.vars()...)
	return cmd.Run() == nil
}

func CosyStatus(ctx context.Context) (runtime, weights bool) {
	c, err := cosyPaths(ctx)
	if err != nil {
		return
	}
	runtime = c.envReady(ctx)
	for _, src := range cosySources {
		runtime = runtime && isFile(filepath.Join(c.root, src.dir, src.entry))
	}
	dir := filepath.Join(c.root, "weights")
	// Время проверки весов определяется объёмом чтения: конфигурация и веса LLM сильно отличаются размером.
	var total, done int64
	var sizes []int64
	if activity.CheckReporter(ctx) != nil {
		sizes = make([]int64, len(cosyWeights))
		for i, a := range cosyWeights {
			if info, err := os.Stat(filepath.Join(dir, a.name)); err == nil {
				sizes[i] = info.Size()
				total += sizes[i]
			}
		}
	}
	for i, a := range cosyWeights {
		fileCtx := ctx
		if total > 0 {
			fileCtx = activity.CheckRange(ctx, a.name, float64(done)/float64(total), float64(done+sizes[i])/float64(total))
			done += sizes[i]
		}
		if ctx.Err() != nil || !modelWeightReady(fileCtx, filepath.Join(dir, a.name), a.hash) {
			return runtime, false
		}
	}
	return runtime, true
}

func (c *CosyRuntime) installEnv(ctx context.Context) error {
	if c.envReady(ctx) {
		return nil
	}
	return installModelDir(ctx, c.env, func(tmp string) error {
		py := filepath.Join(tmp, "bin/python")
		if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
			return err
		}
		req := filepath.Join(tmp, "requirements.txt")
		if err := os.WriteFile(req, []byte(cosyRequirements), 0600); err != nil {
			return err
		}
		backend := "cpu"
		if DeviceFrom(ctx).Speech() == GPU {
			backend = "cu128"
		}
		if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--torch-backend", backend, "-r", req); err != nil {
			return err
		}
		if err := modelCommand(ctx, c.vars(), py, "-c", cosyImports); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(tmp, "ready"), []byte(cosyRequirements), 0600)
	})
}

func PrepareCosy(ctx context.Context) (*CosyRuntime, error) {
	c, err := cosyPaths(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := lockModelInstall(ctx, c.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	for _, src := range cosySources {
		dir := filepath.Join(c.root, src.dir)
		if isFile(filepath.Join(dir, src.entry)) {
			continue
		}
		name := src.dir + ".tar.gz"
		if err := prepare(ctx, c.root, bundle{src.url, []artifact{{name, "", src.sha}}}); err != nil {
			return nil, err
		}
		err := installModelDir(ctx, dir, func(tmp string) error {
			return modelCommand(ctx, nil, "tar", "-xzf", filepath.Join(c.root, name), "-C", tmp, "--strip-components=1", "--no-same-owner")
		})
		if err != nil {
			return nil, err
		}
	}
	if err := c.installEnv(ctx); err != nil {
		return nil, fmt.Errorf("установка окружения CosyVoice 3: %w", err)
	}
	dir := filepath.Join(c.root, "weights")
	for _, a := range cosyWeights {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !modelWeightReady(ctx, filepath.Join(dir, a.name), a.hash) {
			if err := prepare(ctx, dir, bundle{cosyURL + a.name, []artifact{{a.name, "", a.hash}}}); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func (c *CosyRuntime) Synthesize(ctx context.Context, reference, text, output, adapter, transcript, voice string, budget uint64) error {
	// Вход энкодера CosyVoice ограничен 30 секундами и частотой от 16 кГц.
	if c.fish || c.omni || c.speroSource != "" {
		req := cosyRequest{Reference: reference, Text: text, Output: output, Adapter: adapter, Transcript: transcript, Voice: voice}
		if c.omni {
			return synthesizeOmni(ctx, req, func(req cosyRequest) error { return c.request(ctx, budget, req) })
		}
		return c.request(ctx, budget, req)
	}
	ref := filepath.Join(filepath.Dir(output), "reference.wav")
	if err := modelCommand(ctx, nil, "ffmpeg", "-nostdin", "-loglevel", "error", "-y", "-i", reference, "-t", "29.9", "-ac", "1", "-ar", "24000", "-c:a", "pcm_s16le", ref); err != nil {
		return err
	}
	return c.request(ctx, budget, cosyRequest{Reference: ref, Text: text, Output: output, Adapter: adapter})
}

func (c *CosyRuntime) Train(ctx context.Context, manifest, output string, budget uint64) error {
	return c.TrainCompared(ctx, manifest, output, budget, "", "")
}

func (c *CosyRuntime) TrainCompared(ctx context.Context, manifest, output string, budget uint64, previous, voice string) error {
	env := c.vars()
	if c.speroSource != "" {
		env = append(env, "SPERO_VOICE="+voice)
	}
	device := DeviceFrom(ctx).Speech()
	if device == CPU {
		env = append(env, "CUDA_VISIBLE_DEVICES=")
	}
	command := []string{"-u", "-c", c.script(true), "train", filepath.Join(c.root, "weights"), device.String(), strconv.FormatUint(budget, 10), manifest, output, previous}
	outputLog := activity.Stderr(ctx)
	if c.speroSource != "" && activity.Enabled(ctx) {
		display := &qwenTrainingOutput{ctx: ctx}
		defer display.flush()
		outputLog = display
	}
	return runModelCommand(ctx, outputLog, env, filepath.Join(c.env, "bin/python"), command...)
}
