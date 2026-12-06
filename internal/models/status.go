package models

import (
	"context"
	"path/filepath"
)

// Status использует тот же перечень файлов и контрольных сумм, что и загрузчик.
type Status struct {
	Runtime, Vosk, RUAccent, Encoder, Converter, Watermark bool
	AccentRuntime, AccentDictionary                        bool
	WhisperModel, WhisperCLI                               bool
}

func Inspect(ctx context.Context) (Status, error) {
	root, err := cacheDir()
	if err != nil {
		return Status{}, err
	}
	ready := func(b bundle) bool {
		for _, a := range b.files {
			if ctx.Err() != nil || digest(filepath.Join(root, a.path)) != a.sha {
				return false
			}
		}
		return true
	}
	_, cli := whisperBinary(root, DeviceFrom(ctx))
	runtimeReady := ready(runtimeFor(ctx))
	if DeviceFrom(ctx) == GPU && !libraryAvailable(cudnnLib) {
		runtimeReady = runtimeReady && ready(cudnnBundle)
	}
	voskReady := ready(voskBundle)
	cpuRuntime := runtimeReady
	if DeviceFrom(ctx) == GPU {
		cpuRuntime = ready(runtimeBundle)
	}
	accentReady := true
	for _, b := range accentBundles {
		accentReady = accentReady && ready(b)
	}
	return Status{AccentRuntime: cpuRuntime, AccentDictionary: voskReady || ready(accentDictionary), Runtime: runtimeReady, Vosk: voskReady, RUAccent: accentReady, Encoder: ready(encoderBundle), Converter: ready(converterBundle), Watermark: ready(watermarkBundle), WhisperModel: ready(whisperModel), WhisperCLI: cli}, ctx.Err()
}
