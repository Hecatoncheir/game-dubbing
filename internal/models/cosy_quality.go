package models

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed cosy_quality.py
var cosyQualityScript string

//go:embed audio_analysis_cache.py
var audioAnalysisCacheScript string

const speakerHash = "a6ac6a63997761ae2997373e2ee1c47040854b4b759ea41ec48e4e42df0f4d73"

const dnsHash = "269fbebdb513aa23cddfbb593542ecc540284a91849ac50516870e1ac78f6edd"

var dnsModel = bundle{"https://raw.githubusercontent.com/microsoft/DNS-Challenge/785ab12275d5cf9341c5e946b0eee9f8825ece3b/DNSMOS/DNSMOS/sig_bak_ovr.onnx", []artifact{{"dnsmos.onnx", "", dnsHash}}}

func CosyQualityReady(ctx context.Context) bool {
	c, err := cosyPaths(ctx)
	return err == nil && modelWeightReady(ctx, filepath.Join(c.root, "dnsmos.onnx"), dnsHash) && modelWeightReady(ctx, filepath.Join(c.root, "weights", "campplus.onnx"), speakerHash)
}

func PrepareCosyQuality(ctx context.Context) error {
	c, err := cosyPaths(ctx)
	if err != nil {
		return err
	}
	lock, err := lockModelInstall(ctx, c.root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := prepare(ctx, filepath.Join(c.root, "weights"), bundle{cosyURL + "campplus.onnx", []artifact{{"campplus.onnx", "", speakerHash}}}); err != nil {
		return err
	}
	return prepare(ctx, c.root, dnsModel)
}

func (c *CosyRuntime) RankClips(ctx context.Context, input, output, cacheDir string) error {
	if err := PrepareCosyQuality(ctx); err != nil {
		return err
	}
	quality, err := cosyPaths(ctx)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(cacheDir, 0755); err != nil {
		return err
	}
	// Новая версия извлечения признаков или другие веса получают отдельный кэш.
	version := sha256.Sum256([]byte("audio-analysis-v1:" + speakerHash + ":" + dnsHash))
	cache := filepath.Join(cacheDir, fmt.Sprintf("%x.sqlite3", version))
	err = modelCommand(ctx, c.vars(), filepath.Join(c.env, "bin/python"), "-u", "-c", audioAnalysisCacheScript+"\n"+cosyQualityScript, input, filepath.Join(quality.root, "weights", "campplus.onnx"), filepath.Join(quality.root, "dnsmos.onnx"), output, cache)
	if err != nil && ctx.Err() == nil {
		if message, e := os.ReadFile(output + ".error"); e == nil {
			return fmt.Errorf("%s: %w", message, err)
		}
	}
	return err
}
