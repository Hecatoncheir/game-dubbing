package models

import (
	"context"
	"path/filepath"

	"game-dubbing/internal/activity"
)

// Status использует тот же перечень файлов и контрольных сумм, что и загрузчик.
type Status struct {
	Runtime, RUAccent, Encoder, Converter, Watermark bool
	AccentRuntime                                    bool
	WhisperModel, WhisperCLI                         bool
}

func Inspect(ctx context.Context) (Status, error) {
	root, err := cacheDir()
	if err != nil {
		return Status{}, err
	}
	total := 1 + len(accentBundles) + 4 // Библиотека, RUAccent, три графа OpenVoice и Whisper.
	gpu := DeviceFrom(ctx) == GPU
	needCUDNN := gpu && !libraryAvailable(cudnnLib)
	if gpu {
		total++
	}
	if needCUDNN {
		total++
	}
	checked := 0
	ready := func(b bundle) bool {
		start := float64(checked)
		checked++
		for i, a := range b.files {
			from := (start + float64(i)/float64(len(b.files))) / float64(total)
			to := (start + float64(i+1)/float64(len(b.files))) / float64(total)
			fileCtx := activity.CheckRange(ctx, a.path, from, to)
			if ctx.Err() != nil || checkDigest(fileCtx, filepath.Join(root, a.path)) != a.sha {
				return false
			}
		}
		return true
	}
	_, cli := whisperBinary(root, DeviceFrom(ctx))
	runtimeReady := ready(runtimeFor(ctx))
	if needCUDNN {
		runtimeReady = runtimeReady && ready(cudnnBundle)
	}
	cpuRuntime := runtimeReady
	if gpu {
		cpuRuntime = ready(runtimeBundle)
	}
	accentReady := true
	for _, b := range accentBundles {
		accentReady = accentReady && ready(b)
	}
	return Status{AccentRuntime: cpuRuntime, Runtime: runtimeReady, RUAccent: accentReady, Encoder: ready(encoderBundle), Converter: ready(converterBundle), Watermark: ready(watermarkBundle), WhisperModel: ready(whisperModel), WhisperCLI: cli}, ctx.Err()
}
