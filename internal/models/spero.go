package models

import (
	"context"
	_ "embed"
	"os"
	"path/filepath"
)

const speroBaseRevision = "fd4b254389122332181a7c3db7f27e918eec64e3"
const speroRevision = "3c4be12904574d401da66b390db6e621a98b35f6"

//go:embed spero_synth.py
var speroScript string

//go:embed spero_train.py
var speroTrainScript string

var speroAssets = []modelAsset{
	{"LICENSE", "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"},
	{"NOTICE", "78dc67d9d9e28378aba589a63967c9f64ac525a31fe8498eb77c7607edff9fb2"},
	{"weights/manifest.json", "5970ec48cfb092853d3481139bc6cec2989479f612560d680388d5e5c843baa5"},
	{"weights/anchor.safetensors", "b8bec071181460e814fe22a7d9d65182ca31cf0aff036248cce496c75c40358d"},
	{"weights/spero-f1.safetensors", "3ec623611c2fb82f7e395a9b4fbd952271085e2a2c87ccaecb3a97ea6e8f99e7"},
	{"weights/spero-m1.safetensors", "ff84cba5ccb588ec25ee7eb38015b5a9a3517946ebb409d1e8f505fd7b80fe60"},
}

func speroPaths(ctx context.Context) (*CosyRuntime, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	q, err := qwenDir()
	if err != nil {
		return nil, err
	}
	return &CosyRuntime{
		root:        filepath.Join(cache, "game-dubbing", "spero-1", speroRevision),
		speroSource: filepath.Join(q, "source"),
		env:         trainingEnv(WithDevice(ctx, DeviceFrom(ctx).Speech()), q),
	}, nil
}

func (c *CosyRuntime) speroWeights(ctx context.Context, install bool) (bool, error) {
	base := filepath.Join(filepath.Dir(c.root), speroBaseRevision)
	check := func(root, url string, asset modelAsset) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if modelWeightReady(ctx, filepath.Join(root, asset.name), asset.hash) {
			return true, nil
		}
		if !install {
			return false, nil
		}
		err := prepare(ctx, root, bundle{url + asset.name, []artifact{{asset.name, "", asset.hash}}})
		return err == nil, err
	}
	// У обеих версий Qwen3-TTS одинаковые токенизаторы и разные веса и конфигурация модели.
	for _, a := range trainingAssets {
		switch a.name {
		case "config.json":
			a.hash = "b4f01752d15a488abde3e1ab44723ae4f4b9e68a4037257b098b3737893cc1f9"
		case "model.safetensors":
			a.hash = "38fc7fc51c5e776e840414b6fd443962e9411b9654888fd7913e4da643cb857c"
		}
		if ok, err := check(base, "https://huggingface.co/Qwen/Qwen3-TTS-12Hz-1.7B-Base/resolve/"+speroBaseRevision+"/", a); !ok {
			return false, err
		}
	}
	for _, a := range speroAssets {
		if ok, err := check(c.root, "https://huggingface.co/cloud0day3/spero-1/resolve/"+speroRevision+"/", a); !ok {
			return false, err
		}
	}
	return true, nil
}

func SperoStatus(ctx context.Context) (runtime, weights bool) {
	c, err := speroPaths(ctx)
	if err != nil {
		return
	}
	weights, _ = c.speroWeights(ctx, false)
	return isFile(filepath.Join(c.env, "bin/python")) && isFile(filepath.Join(c.speroSource, "qwen_tts/inference/qwen3_tts_model.py")), weights
}

func PrepareSpero(ctx context.Context) (*CosyRuntime, error) {
	c, err := speroPaths(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := lockModelInstall(ctx, c.root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := prepareQwenPython(WithDevice(ctx, DeviceFrom(ctx).Speech()), filepath.Dir(c.speroSource)); err != nil {
		return nil, err
	}
	if _, err := c.speroWeights(ctx, true); err != nil {
		return nil, err
	}
	return c, nil
}
