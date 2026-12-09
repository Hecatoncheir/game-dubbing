package dub

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFittingPausesPreservesSpeechAtNaturalTempo(t *testing.T) {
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
		{"начало и внутренняя пауза", 16000, []span{{1600, 5600}, {9000, 13400}}, []span{{800, 3200}, {5000, 7100}}, []span{{1600, 4000}, {7400, 9500}}},
		{"короткий дубль с длинной паузой", 16000, []span{{0, 3200}, {4800, 16000}}, []span{{0, 2000}, {5200, 7200}}, []span{{0, 2000}, {3600, 5600}}},
		{"равная длина с короткой паузой", 8000, []span{{0, 2000}, {4000, 8000}}, []span{{0, 2400}, {3360, 5600}}, []span{{0, 2400}, {4400, 6640}}},
		{"дубль длиннее только из-за тишины", 7200, []span{{0, 2400}, {4000, 7200}}, []span{{0, 1600}, {4800, 7200}}, []span{{0, 1600}, {3200, 5600}}},
		{"позднее начало оригинала", 12000, []span{{6400, 10800}}, []span{{800, 5800}}, []span{{4800, 9800}}},
		{"равная длина при разных паузах", 8000, []span{{0, 3200}, {4800, 8000}}, []span{{800, 4000}}, []span{{800, 4000}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			speed := 1.0
			o := options{maxSpeed: &speed, reference: filepath.Join(dir, "original.wav"), output: filepath.Join(dir, "output.wav"), english: "One. Two.", text: "Раз. Два."}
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
			if speed != 1 {
				t.Fatalf("добавление тишины изменило темп: %.3f", speed)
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

func TestReviewSpeedMeasuresSpeechAfterRemovingPauses(t *testing.T) {
	if _, err := exec.LookPath("rubberband"); err != nil {
		t.Skip("нужен Rubber Band")
	}
	const rate = 16000
	src := pcm16{1, rate, make([]byte, 2*rate*2)}
	for i := 1000; i < 13000; i++ {
		le.PutUint16(src.samples[2*i:], uint16(5000+i%1000))
	}
	dir := t.TempDir()
	speed := 1.0
	o := options{text: "Вот.", english: "Here.", maxSpeed: &speed}
	ref := wavInfo{Channels: 1, Rate: rate, Frames: 10000}
	o.output = filepath.Join(dir, "out.wav")
	err := fitNatural(context.Background(), src, phrasing{speech: span{2000, 8000}}, phrasing{speech: span{1000, 13000}}, ref, o, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := 12000.0 / float64(ref.Frames)
	if speed != want {
		t.Fatalf("замер %.4f, ожидалось %.4f", speed, want)
	}
}

func TestNaturalFitReclaimsOnlyQuietLead(t *testing.T) {
	const rate = 1000
	src := pcm16{channels: 2, rate: rate, samples: make([]byte, 1500*4)}
	// Призвук в левом канале, затем тишина и слово в правом.
	for i := 10; i < 180; i++ {
		le.PutUint16(src.samples[4*i:], 200)
	}
	for i := 1050; i < 1480; i++ {
		le.PutUint16(src.samples[4*i+2:], uint16(4000+i))
	}
	ref := wavInfo{Rate: rate, Frames: 658}
	dub := phrasing{speech: span{12, 1478}, pauses: []span{{170, 1050}}}
	for _, profile := range []bool{false, true} {
		speed := 1.0
		o := options{naturalOnly: profile, maxSpeed: &speed, text: "Принято.", output: filepath.Join(t.TempDir(), "out.wav")}
		if profile {
			o.timing = &takeTiming{}
		}
		if err := fitNatural(context.Background(), src, phrasing{speech: span{0, 550}}, dub, ref, o, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		got, err := readWave(o.output)
		if err != nil {
			t.Fatal(err)
		}
		if speed != 1 || got.frames() != 658 ||
			!bytes.Equal(got.samples[:170*4], src.samples[10*4:180*4]) ||
			!bytes.Equal(got.samples[(658-430)*4:], src.samples[1050*4:1480*4]) {
			t.Fatal("призвук и слово должны помещаться без изменения отсчётов")
		}
	}
	// Пауза между двумя отчётливыми словами должна оставаться внутри реплики.
	le.PutUint16(src.samples[50*4+2:], 3200)
	if gap := earlyQuietGap(src, dub.speech); gap.length() != 0 {
		t.Fatal("пауза после первого слова ошибочно принята за начальную", gap)
	}
}
