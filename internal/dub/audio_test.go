package dub

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFittingShortDubOnlyInsertsSilence(t *testing.T) {
	// Проверяем обычный путь обработки WAV. Для короткой реплики достаточно FFmpeg.
	bin := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("для проверки нужен %s", name)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	const rate = 8000
	wave := func(frames int, speech []span) pcm16 {
		p := pcm16{channels: 2, rate: rate, samples: make([]byte, frames*4)}
		for _, s := range speech {
			for i := s.start; i < s.end; i++ {
				v := int16(5000 + (i-s.start)*73%4096)
				le.PutUint16(p.samples[i*4:], uint16(v))
				le.PutUint16(p.samples[i*4+2:], uint16(-v))
			}
		}
		return p
	}
	for _, tc := range []struct {
		name                string
		refFrames           int
		original, dub, want []span
	}{
		{"тишина в конце", 16000, []span{{0, 16000}}, []span{{0, 8000}}, []span{{0, 8000}}},
		{"начало и внутренняя пауза", 16000, []span{{1600, 5600}, {9000, 13400}}, []span{{800, 3200}, {5000, 7100}}, []span{{1600, 4000}, {9000, 11100}}},
		{"позднее начало оригинала", 12000, []span{{6400, 10800}}, []span{{800, 5800}}, []span{{4800, 9800}}},
		{"равная длина при разных паузах", 8000, []span{{0, 3200}, {4800, 8000}}, []span{{800, 4000}}, []span{{800, 4000}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			o := options{reference: filepath.Join(dir, "original.wav"), output: filepath.Join(dir, "output.wav"), english: "One. Two.", text: "Раз. Два."}
			source := filepath.Join(dir, "source.wav")
			if err := writePCM(o.reference, wave(tc.refFrames, tc.original)); err != nil {
				t.Fatal(err)
			}
			if err := writePCM(source, wave(8000, tc.dub)); err != nil {
				t.Fatal(err)
			}
			ref := wavInfo{Rate: rate, Frames: int64(tc.refFrames), Channels: 2}
			if err := fit(context.Background(), source, ref, dir, o); err != nil {
				t.Fatal(err)
			}
			got, err := readWave(o.output)
			if err != nil {
				t.Fatal(err)
			}
			if got.rate != rate || got.channels != 2 || !bytes.Equal(got.samples, wave(tc.refFrames, tc.want).samples) {
				t.Fatalf("должны совпасть отсчёты обоих каналов, положение речи и тишины")
			}
		})
	}
}
