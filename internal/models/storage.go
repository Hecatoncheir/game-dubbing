package models

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"game-dubbing/internal/platform"
)

// В списке движков достаточно проверить наличие файлов. Перед установкой и
// запуском обычные проверки по-прежнему сверяют контрольные суммы.
type presenceKey struct{}

func CheckFilePresence(ctx context.Context) context.Context {
	return context.WithValue(ctx, presenceKey{}, true)
}

type storedPart struct{ root, name string }

func engineParts(id string) ([]storedPart, error) {
	base, err := cacheDir()
	if err != nil {
		return nil, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	speroBase := filepath.Join(cache, "game-dubbing", "spero-1")
	var parts []storedPart
	add := func(root string, names ...string) {
		for _, name := range names {
			parts = append(parts, storedPart{root, name})
		}
	}
	// Qwen и Spero используют один исходный пакет и среды обучения. Последний
	// из двух удаляемых движков освобождает также общую часть.
	qwen := filepath.Join(base, qwenRoot)
	qwenPython := func() { add(qwen, "source", sourceArchive, "train-v1-cpu", "train-v1-cu128") }
	switch id {
	case "spero-1":
		add(speroBase, speroRevision, speroBaseRevision)
		if !hasQwenFiles(qwen) {
			qwenPython()
		}
	case "qwen3-tts":
		add(qwen, "weights")
		for _, model := range ggufAssets {
			add(qwen, model.name)
		}
		for _, device := range []Device{CPU, GPU} {
			name, _ := runtimeArchive(device)
			add(qwen, name, name+".tar.gz")
		}
		if !exists(filepath.Join(speroBase, speroRevision)) && !exists(filepath.Join(speroBase, speroBaseRevision)) {
			qwenPython()
		}
	case "cosyvoice3":
		c, err := cosyPaths(context.Background())
		if err != nil {
			return nil, err
		}
		add(c.root, "env-v1-cpu", "env-v1-gpu")
		for _, src := range cosySources {
			add(c.root, src.dir, src.dir+".tar.gz")
		}
		// CAMPPlus и DNSMOS нужны всем движкам с отбором корпуса для LoRA.
		for _, asset := range cosyWeights {
			if asset.name != "campplus.onnx" {
				add(c.root, filepath.Join("weights", asset.name))
			}
		}
	case "fish-s2-pro", "voxcpm2", "omnivoice":
		root := filepath.Join(base, id)
		add(root, "weights", "env-v1-cpu", "env-v1-gpu")
		if id == "fish-s2-pro" {
			add(root, "source", "source.tar.gz")
		}
	case "silero":
		root := filepath.Join(base, "silero-v5-ru")
		add(root, sileroFile, "env-v1-cpu", "env-v1-gpu")
		// Отпечатки персонажей используют отдельный энкодер OpenVoice.
		for _, b := range []bundle{converterBundle, watermarkBundle} {
			add(base, b.files[0].path)
		}
	case MMSRussian, Piper:
		add(filepath.Join(base, id), "env-v1-cpu", "weights", "voices")
	default:
		return nil, fmt.Errorf("неизвестный движок %q", id)
	}
	return parts, nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func hasQwenFiles(dir string) bool {
	if exists(filepath.Join(dir, "weights")) {
		return true
	}
	for _, a := range ggufAssets {
		if exists(filepath.Join(dir, a.name)) {
			return true
		}
	}
	for _, d := range []Device{CPU, GPU} {
		name, _ := runtimeArchive(d)
		if exists(filepath.Join(dir, name)) || exists(filepath.Join(dir, name+".tar.gz")) {
			return true
		}
	}
	return false
}

func HasEngineFiles(id string) (bool, error) {
	parts, err := engineParts(id)
	for _, part := range parts {
		if exists(filepath.Join(part.root, part.name)) {
			return true, nil
		}
	}
	return false, err
}

func RemoveEngineFiles(ctx context.Context, id string) error {
	parts, err := engineParts(id)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(part.root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("ожидалась директория модели: %s", part.root)
		}
		root, err := os.OpenRoot(part.root)
		if err != nil {
			return err
		}
		err = root.RemoveAll(part.name)
		root.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// Общая блокировка разрешает параллельный синтез. Только удаление требует
// исключительного доступа, включая общие файлы Qwen и Spero.
func EngineLease(id string, remove bool) (*os.File, error) {
	if id == "spero-1" {
		id = "qwen3-tts"
	}
	root, err := Root()
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(root, "."+id+".use.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	try := platform.TryReadLock
	if remove {
		try = platform.TryLock
	}
	if err = try(lock); err != nil {
		lock.Close()
		return nil, fmt.Errorf("файлы движка заняты другой операцией: %w", err)
	}
	return lock, nil
}

func VoiceConversionPresent() bool {
	dir, err := cacheDir()
	if err != nil {
		return false
	}
	for _, b := range []bundle{encoderBundle, converterBundle, watermarkBundle} {
		if !isFile(filepath.Join(dir, b.files[0].path)) {
			return false
		}
	}
	return true
}
