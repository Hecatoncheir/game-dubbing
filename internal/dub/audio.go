package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"game-dubbing/internal/activity"
)

type wavInfo struct {
	Channels int    `json:"channels"`
	Rate     int    `json:"sample_rate,string"`
	Frames   int64  `json:"duration_ts"`
	TimeBase string `json:"time_base"`
}

func (w wavInfo) seconds() float64 { return float64(w.Frames) / float64(w.Rate) }

func probe(ctx context.Context, path string) (wavInfo, error) {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=sample_rate,time_base,duration_ts,channels", "-of", "json", "-i", path)
	cmd.Stderr = activity.Stderr(ctx)
	data, err := cmd.Output()
	if err != nil {
		return wavInfo{}, fmt.Errorf("чтение %s: %w", path, err)
	}
	var result struct{ Streams []wavInfo }
	if err := json.Unmarshal(data, &result); err != nil {
		return wavInfo{}, err
	}
	if len(result.Streams) == 0 {
		return wavInfo{}, fmt.Errorf("нет звуковой дорожки в %s", path)
	}
	w := result.Streams[0]
	if w.Frames <= 0 || w.Rate <= 0 || w.TimeBase != "1/"+strconv.Itoa(w.Rate) {
		return wavInfo{}, fmt.Errorf("не удалось определить число отсчётов в %s", path)
	}
	return w, nil
}

func runAudioTool(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = activity.Stderr(ctx)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func fit(ctx context.Context, path string, ref wavInfo, dir, output string) error {
	source := filepath.Join(dir, "resampled.wav")
	if err := runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", path, "-map", "0:a:0",
		"-af", "aresample=resampler=soxr:precision=20", "-ar", strconv.Itoa(ref.Rate),
		"-c:a", "pcm_s16le", source); err != nil {
		return err
	}
	fitted := filepath.Join(dir, "fitted.wav")
	if err := runAudioTool(ctx, "rubberband", "-q", "-3", "-D",
		fmt.Sprintf("%.12f", ref.seconds()), source, fitted); err != nil {
		return err
	}
	got, err := probe(ctx, fitted)
	if err != nil {
		return err
	}
	if got.Frames != ref.Frames || got.Rate != ref.Rate {
		return fmt.Errorf("ожидалось %d отсчётов при %d Гц, получено %d при %d Гц",
			ref.Frames, ref.Rate, got.Frames, got.Rate)
	}
	return os.Rename(fitted, output)
}
