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
		return wavInfo{}, fmt.Errorf("чтение %s: %w", path, activity.CommandError(ctx, err))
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
		return fmt.Errorf("%s: %w", name, activity.CommandError(ctx, err))
	}
	return nil
}

func (o options) stretch(ctx context.Context, source, fitted string, input, frames, rate int) error {
	if o.maxSpeed != nil {
		*o.maxSpeed = max(*o.maxSpeed, float64(input)/float64(frames))
	}
	return runAudioTool(ctx, "rubberband", "-q", "-3", "-D", fmt.Sprintf("%.12f", float64(frames)/float64(rate)), source, fitted)
}

func fit(ctx context.Context, path string, ref wavInfo, dir string, o options) error {
	source := filepath.Join(dir, "resampled.wav")
	if err := runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", path, "-map", "0:a:0",
		"-af", "aresample=resampler=soxr:precision=20", "-ar", strconv.Itoa(ref.Rate),
		"-c:a", "pcm_s16le", source); err != nil {
		return err
	}
	fitted := filepath.Join(dir, "fitted.wav")
	info, err := probe(ctx, source)
	if err != nil {
		return err
	}
	if info.Frames == ref.Frames && info.Rate == ref.Rate {
		return os.Rename(source, o.output)
	}
	if info.Frames < ref.Frames {
		activity.Printf(ctx, "Сохраняю темп дубля, добавляю %.3f с тишины\n", float64(ref.Frames-info.Frames)/float64(ref.Rate))
	}
	original, err := detectPhrasing(ctx, o.reference, int(ref.Frames), ref.Rate)
	if err != nil {
		return err
	}
	dub, err := detectPhrasing(ctx, source, int(info.Frames), ref.Rate)
	if err != nil {
		return err
	}
	if original.speech.length() >= ref.Rate/10 && dub.speech.length() >= ref.Rate/10 && info.Channels <= 2 && ref.Frames < int64(1<<32-44)/int64(2*info.Channels) && (original.speech.length() != int(ref.Frames) || len(original.pauses) > 0) {
		pcm, err := readWave(source)
		if err != nil {
			return err
		}
		if pcm.frames() != int(info.Frames) {
			return fmt.Errorf("не совпала длина исходной записи")
		}
		if err := fitPhrases(ctx, pcm, original, dub, ref, o, dir, fitted); err != nil {
			return err
		}
	} else if info.Frames < ref.Frames {
		err = runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", source,
			"-af", fmt.Sprintf("apad=whole_len=%d", ref.Frames), "-c:a", "pcm_s16le", fitted)
	} else {
		err = o.stretch(ctx, source, fitted, int(info.Frames), int(ref.Frames), ref.Rate)
	}
	if err != nil {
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
	return os.Rename(fitted, o.output)
}
