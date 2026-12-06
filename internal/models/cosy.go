package models

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const cosyURL = "https://huggingface.co/FunAudioLLM/Fun-CosyVoice3-0.5B-2512/resolve/29e01c4e8d000f4bcd70751be16fa94bf3d85a18/"

var cosyWeights = []modelAsset{
	{"CosyVoice-BlankEN/config.json", "168aa1bd401abc3bc262ba15ba4e499627a8b4e006e9d050b47c22de20660185"},
	{"CosyVoice-BlankEN/generation_config.json", "e558847a8b4402616f1273797b015104dc266fe4b520056fca88823ba8f8ebe6"},
	{"CosyVoice-BlankEN/merges.txt", "ac8ff86a72bee70828fbc1119bc4398c6f3a9a6e490d7b0dbe917be025478bd0"},
	{"CosyVoice-BlankEN/model.safetensors", "130282af0dfa9fe5840737cc49a0d339d06075f83c5a315c3372c9a0740d0b96"},
	{"CosyVoice-BlankEN/tokenizer_config.json", "482bd979881423375ca5414e4e0d94cd7c5349dbb17fffd46b4d36d71e62a1bc"},
	{"CosyVoice-BlankEN/vocab.json", "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910"},
	{"campplus.onnx", "a6ac6a63997761ae2997373e2ee1c47040854b4b759ea41ec48e4e42df0f4d73"},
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

type CosyRuntime struct{ root, env string }

func cosyPaths(ctx context.Context) (*CosyRuntime, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, "cosyvoice3-0.5b-2512")
	return &CosyRuntime{root, filepath.Join(root, "env-v1-"+strings.ToLower(DeviceFrom(ctx).Speech().String()))}, nil
}

func (c *CosyRuntime) vars() []string {
	return []string{
		"PYTHONPATH=" + filepath.Join(c.root, "source") + ":" + filepath.Join(c.root, "matcha"),
		"PYTHONNOUSERSITE=1", "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1",
		"TOKENIZERS_PARALLELISM=false", "OMP_NUM_THREADS=3", "MKL_NUM_THREADS=3", "OPENBLAS_NUM_THREADS=2",
	}
}

const cosyImports = "from peft import inject_adapter_in_model; from cosyvoice.cli.cosyvoice import AutoModel; from cosyvoice.dataset import processor; from cosyvoice.flow import flow_matching; from cosyvoice.hifigan import generator"

// Веса CPU и CUDA общие. При повторном открытии меню внутри одного запуска
// не перечитываем несколько гигабайт, если проверенный файл остался прежним.
var checkedCosyWeights sync.Map

func cosyWeightReady(path, checksum string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	key := path + ":" + checksum
	if previous, ok := checkedCosyWeights.Load(key); ok {
		old := previous.(os.FileInfo)
		if os.SameFile(info, old) && info.Size() == old.Size() && info.ModTime() == old.ModTime() {
			return true
		}
	}
	if digest(path) != checksum {
		return false
	}
	checkedCosyWeights.Store(key, info)
	return true
}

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
	for _, a := range cosyWeights {
		if ctx.Err() != nil || !cosyWeightReady(filepath.Join(c.root, "weights", a.name), a.hash) {
			return runtime, false
		}
	}
	return runtime, true
}

// Сначала полностью готовим замену. При восстановлении существующего каталога
// атомарный обмен оставляет старую установку доступной вплоть до публикации.
func installCosyDir(ctx context.Context, dir string, build func(string) error) error {
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := build(tmp); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err == nil {
		return nil
	} else if !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	return unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dir, unix.RENAME_EXCHANGE)
}

func (c *CosyRuntime) installEnv(ctx context.Context) error {
	if c.envReady(ctx) {
		return nil
	}
	return installCosyDir(ctx, c.env, func(tmp string) error {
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
	if err := os.MkdirAll(c.root, 0755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(c.root, "install.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("блокировка установки CosyVoice 3: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	for _, src := range cosySources {
		dir := filepath.Join(c.root, src.dir)
		if isFile(filepath.Join(dir, src.entry)) {
			continue
		}
		name := src.dir + ".tar.gz"
		if err := prepare(ctx, c.root, bundle{src.url, []artifact{{name, "", src.sha}}}); err != nil {
			return nil, err
		}
		err := installCosyDir(ctx, dir, func(tmp string) error {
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
		if !cosyWeightReady(filepath.Join(dir, a.name), a.hash) {
			if err := prepare(ctx, dir, bundle{cosyURL + a.name, []artifact{{a.name, "", a.hash}}}); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func (c *CosyRuntime) Synthesize(ctx context.Context, reference, text, output, adapter string, budget uint64) error {
	// Вход энкодера CosyVoice ограничен 30 секундами и частотой от 16 кГц.
	ref := filepath.Join(filepath.Dir(output), "reference.wav")
	if err := modelCommand(ctx, nil, "ffmpeg", "-nostdin", "-loglevel", "error", "-y", "-i", reference, "-t", "29.9", "-ac", "1", "-ar", "24000", "-c:a", "pcm_s16le", ref); err != nil {
		return err
	}
	return c.run(ctx, budget, "synth", ref, text, output, adapter)
}

func (c *CosyRuntime) Train(ctx context.Context, manifest, output string, budget uint64) error {
	return c.run(ctx, budget, "train", manifest, output)
}

func (c *CosyRuntime) run(ctx context.Context, budget uint64, mode string, args ...string) error {
	env := c.vars()
	device := DeviceFrom(ctx).Speech()
	if device == CPU {
		env = append(env, "CUDA_VISIBLE_DEVICES=")
	}
	command := []string{"-u", "-c", cosyScript, mode, filepath.Join(c.root, "weights"), device.String(), strconv.FormatUint(budget, 10)}
	return modelCommand(ctx, env, filepath.Join(c.env, "bin/python"), append(command, args...)...)
}
