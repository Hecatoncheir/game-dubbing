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
)

//go:embed silero_synth.py
var sileroScript string

const sileroFile = "v5_ru.pt"
const sileroHash = "7ba04d42340fe0398042eed2e0d12d62e23096d626b1b9feff4dcb1309197ab4"
const sileroTorch = "torch==2.8.0"
const sileroScipy = "scipy>=1.13,<2"

type SileroRuntime struct{ root, env string }

func sileroPaths(ctx context.Context) (*SileroRuntime, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(cache, "silero-v5-ru")
	return &SileroRuntime{root, filepath.Join(root, "env-v1-"+strings.ToLower(DeviceFrom(ctx).Speech().String()))}, nil
}

func (s *SileroRuntime) envReady(ctx context.Context) bool {
	_, err := os.Stat(filepath.Join(s.env, "ready"))
	if err != nil {
		return false
	}
	return exec.CommandContext(ctx, filepath.Join(s.env, "bin/python"), "-I", "-c",
		"import importlib.util as u, sys; sys.exit(not all(u.find_spec(n) for n in ('torch','numpy','scipy')))").Run() == nil
}

func SileroStatus(ctx context.Context) (runtime, weights bool) {
	s, err := sileroPaths(ctx)
	if err != nil {
		return false, false
	}
	return s.envReady(ctx), modelWeightReady(ctx, filepath.Join(s.root, sileroFile), sileroHash)
}

func PrepareSilero(ctx context.Context) (*SileroRuntime, error) {
	s, err := sileroPaths(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := lockModelInstall(ctx, s.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if !s.envReady(ctx) {
		err = installModelDir(ctx, s.env, func(tmp string) error {
			if err := modelCommand(ctx, nil, "uv", "venv", "--relocatable", "--python", "3.12", tmp); err != nil {
				return err
			}
			backend := "cpu"
			if DeviceFrom(ctx).Speech() == GPU {
				backend = "cu128"
			}
			py := filepath.Join(tmp, "bin/python")
			if err := modelCommand(ctx, nil, "uv", "pip", "install", "--python", py, "--torch-backend", backend, sileroTorch, sileroScipy); err != nil {
				return err
			}
			if err := modelCommand(ctx, nil, py, "-I", "-c", "import torch, numpy, scipy.signal"); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(tmp, "ready"), nil, 0600)
		})
		if err != nil {
			return nil, fmt.Errorf("установка окружения Silero TTS: %w", err)
		}
	}
	if !modelWeightReady(ctx, filepath.Join(s.root, sileroFile), sileroHash) {
		b := bundle{"https://models.silero.ai/models/tts/ru/" + sileroFile, []artifact{{sileroFile, "", sileroHash}}}
		if err := prepare(ctx, s.root, b); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *SileroRuntime) Synthesize(ctx context.Context, text, speaker, output string, budget uint64) error {
	env := []string{"OMP_NUM_THREADS=3", "MKL_NUM_THREADS=3", "OPENBLAS_NUM_THREADS=2"}
	device := "cpu"
	if DeviceFrom(ctx).Speech() == GPU {
		device = "cuda"
	} else {
		env = append(env, "CUDA_VISIBLE_DEVICES=")
	}
	return RunInference(ctx, "Silero TTS", speechTimeout(text), func(call context.Context) error {
		return modelCommand(call, env, filepath.Join(s.env, "bin/python"), "-I", "-c", sileroScript,
			filepath.Join(s.root, sileroFile), device, strconv.FormatUint(budget, 10), speaker, text, output)
	})
}
