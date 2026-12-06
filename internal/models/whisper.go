package models

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"game-dubbing/internal/activity"
)

const whisperRevision = "197887742188b0ca0368e350b6815e57a80e1375"
const whisperWeights = "asr/ggml-small-q5_1.bin"

var whisperModel = bundle{"https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-small-q5_1.bin", []artifact{{whisperWeights, "", "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb"}}}

func Whisper(ctx context.Context) (binary, weights string, err error) {
	root, err := Root()
	if err != nil {
		return "", "", err
	}
	if err = prepare(ctx, root, whisperModel); err != nil {
		return "", "", err
	}
	weights = filepath.Join(root, whisperWeights)
	binary, ready := whisperBinary(root, DeviceFrom(ctx).Speech())
	if ready {
		return binary, weights, nil
	}
	if err = buildWhisper(ctx, root, binary); err != nil {
		return "", "", err
	}
	return binary, weights, nil
}

func whisperBinary(root string, device Device) (string, bool) {
	name := "whisper-cli-" + whisperRevision[:10]
	if device == GPU {
		name += "-cuda"
	} else if path, err := exec.LookPath("whisper-cli"); err == nil {
		return path, true
	}
	path := filepath.Join(root, "asr", name)
	info, err := os.Stat(path)
	return path, err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func buildWhisper(ctx context.Context, root, binary string) error {
	const archive = "asr/whisper-" + whisperRevision + ".tar.gz"
	src := bundle{"https://codeload.github.com/ggml-org/whisper.cpp/tar.gz/" + whisperRevision, []artifact{{archive, "", "8c3f3a14c50f38b0cd32856118200d346add3407706fa663b7fd9ce95960510e"}}}
	if err := prepare(ctx, root, src); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(binary), ".build-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	activity.Printf(ctx, "Сборка whisper-cli для локального распознавания речи · %s\n", DeviceFrom(ctx).Speech())
	steps := [][]string{
		{"-E", "tar", "xzf", filepath.Join(root, archive)},
		{"-S", "whisper.cpp-" + whisperRevision, "-B", "build", "-DCMAKE_BUILD_TYPE=Release", "-DBUILD_SHARED_LIBS=OFF", "-DGGML_NATIVE=OFF", "-DWHISPER_BUILD_TESTS=OFF", "-DWHISPER_BUILD_SERVER=OFF", "-DWHISPER_SDL2=OFF"},
		{"--build", "build", "--config", "Release", "--target", "whisper-cli", "--parallel", "4"},
	}
	if DeviceFrom(ctx) == GPU {
		steps[1] = append(steps[1], "-DGGML_CUDA=ON", "-DCMAKE_CUDA_ARCHITECTURES=native")
	}
	if _, err := exec.LookPath("make"); err != nil {
		if _, err := exec.LookPath("ninja"); err == nil {
			steps[1] = append(steps[1], "-G", "Ninja")
		}
	}
	for _, args := range steps {
		cmd := exec.CommandContext(ctx, "cmake", args...)
		// Make, Ninja и компиляторы должны завершиться до удаления каталога сборки.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.Dir = dir
		var log bytes.Buffer
		cmd.Stdout = io.MultiWriter(activity.Stderr(ctx), &log)
		cmd.Stderr = cmd.Stdout
		if err := cmd.Run(); err != nil {
			out := log.Bytes()
			if len(out) > 3000 {
				out = out[len(out)-3000:]
			}
			return fmt.Errorf("сборка whisper-cli (CMake и C++): %w\n%s", activity.CommandError(ctx, err), out)
		}
	}
	return os.Rename(filepath.Join(dir, "build", "bin", "whisper-cli"), binary)
}
