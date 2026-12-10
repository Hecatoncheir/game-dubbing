package models

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

const MMSRussian = "mms-tts-rus"
const Piper = "piper"
const DefaultPiperVoice = "dmitri"

const mmsURL = "https://huggingface.co/facebook/mms-tts-rus/resolve/a6f0f76c028c49175f42074ee79bd3e17ee1dd47/"
const piperURL = "https://huggingface.co/rhasspy/piper-voices/resolve/b955d4c0b44d917ff51af8cd5710545f874ccc54/ru/ru_RU/"

//go:embed preset_synth.py
var presetScript string

var mmsFiles = []artifact{
	{"config.json", "", "d76f3cad35e24a6d10f9d65d833555b7ab8020d8fa8d30eb5d70070ef15ae315"},
	{"model.safetensors", "", "4ed1b47c11a9d3242ec1a094847f8252f7860c96aeb5ce316047985e58fe8759"},
	{"special_tokens_map.json", "", "7807cfe333571a07dbcf74a5ad1e9755da2ff17a43f8fae808a76f48508d621b"},
	{"tokenizer_config.json", "", "8a4d38ec4879e5632899764dae779b6ead35e8e295cc0ed79c2d9d0af648323a"},
	{"vocab.json", "", "05dc299fc7281439c4792e6a6e12fa5f5a7bd4a2cf6b9cc807b602a2ff4e7abb"},
}

var piperVoices = map[string]struct{ model, config string }{
	"denis":  {"879bc365cb14d1380e3f5ed6044162ccf54c99f6161871569b7f830aec3ce841", "5891b94580ae739a8cdc5d17591db6800333f85164d13599aca893883d99b9eb"},
	"dmitri": {"9ed9941bac7373f2ec1be36627e0e71a349a59ca5522d4363fd50701db05193a", "c3741c9c1558fc38e902fd80d39155c32a7d019d7d17e3a43eac66b7bd3fbe09"},
	"irina":  {"4b728cb782e535c3042df35a7f29c08a720e72ceb3ad681d5bc786db4011fadd", "f525573fbc96f2f8c07cb4a1299496bd1aee3b807c81a27f408a6a282310491f"},
	"ruslan": {"0e1ca670683224328d07a6b28d45295dd00de18f50d4b94b62882b8e39681ffa", "430d08ebafe33b6d187a7d7918517b9ab410534230d426db94452b32ebb13de1"},
}

func ValidPiperVoice(voice string) bool {
	_, ok := piperVoices[voice]
	return ok
}

type PresetRuntime struct {
	id, root, env string
}

func presetRuntime(id string) (*PresetRuntime, error) {
	if id != MMSRussian && id != Piper {
		return nil, fmt.Errorf("неизвестный движок с готовым голосом %q", id)
	}
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, id)
	return &PresetRuntime{id, root, filepath.Join(root, "env-v1-cpu")}, nil
}

func (r *PresetRuntime) files(voice string) (string, string, []artifact, error) {
	if r.id == MMSRussian {
		return filepath.Join(r.root, "weights"), mmsURL, mmsFiles, nil
	}
	if voice == "" {
		voice = DefaultPiperVoice
	}
	hashes, ok := piperVoices[voice]
	if !ok {
		return "", "", nil, fmt.Errorf("неизвестный голос Piper %q, выберите denis, dmitri, irina или ruslan", voice)
	}
	name := "ru_RU-" + voice + "-medium.onnx"
	base := piperURL + voice + "/medium/"
	return filepath.Join(r.root, "voices", voice), base, []artifact{
		{name, "", hashes.model},
		{name + ".json", "", hashes.config},
	}, nil
}

func presetPython(env string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(env, "Scripts", "python.exe")
	}
	return filepath.Join(env, "bin", "python")
}

func (r *PresetRuntime) envReady() bool {
	return isFile(filepath.Join(r.env, "ready")) && isFile(presetPython(r.env))
}

func PresetStatus(ctx context.Context, id string) (installed, weights bool) {
	r, err := presetRuntime(id)
	if err != nil {
		return false, false
	}
	dir, _, files, err := r.files("")
	if err != nil {
		return r.envReady(), false
	}
	return r.envReady(), presetWeightsReady(ctx, dir, files)
}

func presetWeightsReady(ctx context.Context, dir string, files []artifact) bool {
	for _, a := range files {
		if !modelWeightReady(ctx, filepath.Join(dir, a.path), a.sha) {
			return false
		}
	}
	return true
}

func (r *PresetRuntime) installEnv(ctx context.Context) error {
	return installModelDir(ctx, r.env, func(tmp string) error {
		if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
			return err
		}
		py := presetPython(tmp)
		packages := []string{"piper-tts==1.9.0"}
		check := "from piper_tts import PiperVoice"
		if r.id == MMSRussian {
			packages = []string{"--torch-backend", "cpu", "torch==2.8.0", "transformers==5.4.0", "numpy<3"}
			if runtime.GOOS == "darwin" {
				packages = packages[2:]
			}
			check = "from transformers import VitsModel, VitsTokenizer; import torch, numpy"
		}
		if err := modelCommand(ctx, nil, "uv", append([]string{"pip", "install", "--python", py}, packages...)...); err != nil {
			return err
		}
		if err := modelCommand(ctx, nil, py, "-I", "-c", check); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(tmp, "ready"), []byte("1\n"), 0600)
	})
}

func PreparePreset(ctx context.Context, id, voice string) (*PresetRuntime, error) {
	r, err := presetRuntime(id)
	if err != nil {
		return nil, err
	}
	dir, base, files, err := r.files(voice)
	if err != nil {
		return nil, err
	}
	if r.envReady() && presetWeightsReady(ctx, dir, files) {
		return r, nil
	}
	lock, err := lockModelInstall(ctx, r.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if !r.envReady() {
		if _, err := exec.LookPath("uv"); err != nil {
			return nil, fmt.Errorf("%s: для установки окружения нужна программа uv", id)
		}
		if err := r.installEnv(ctx); err != nil {
			return nil, fmt.Errorf("установка окружения %s: %w", id, err)
		}
	}
	for _, a := range files {
		if !modelWeightReady(ctx, filepath.Join(dir, a.path), a.sha) {
			if err := prepare(ctx, dir, bundle{base + a.path, []artifact{a}}); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

func (r *PresetRuntime) Synthesize(ctx context.Context, voice, text, output string) error {
	dir, _, files, err := r.files(voice)
	if err != nil {
		return err
	}
	input := dir
	if r.id == Piper {
		input = filepath.Join(dir, files[0].path)
	}
	env := []string{"OMP_NUM_THREADS=3", "MKL_NUM_THREADS=3", "HF_HUB_OFFLINE=1"}
	return RunInference(ctx, r.id, speechTimeout(text), func(call context.Context) error {
		return modelCommand(call, env, presetPython(r.env), "-I", "-c", presetScript,
			r.id, input, text, output)
	})
}
