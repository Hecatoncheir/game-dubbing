package dub

import (
	"bytes"
	"context"
	"math"
	"os/exec"
	"path/filepath"
	"testing"
)

// Частота проверяется по переходам через ноль независимо от детектора основного тона.
func TestRenderTransfersPitchWithoutMovingSilence(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool)
		}
	}
	const rate = 24000
	wave := func(expressive bool) pcm16 {
		p := pcm16{2, rate, make([]byte, 2*rate*4)}
		phase := 0.
		for i := range p.frames() {
			f, amp := 160., 7000.
			if expressive {
				f, amp = 215., 9000.
				if i >= rate {
					f, amp = 135., 5000.
				}
			}
			phase += 2 * math.Pi * f / rate
			if i >= rate*8/10 && i < rate*12/10 {
				continue
			}
			v := int16(amp * math.Sin(phase))
			le.PutUint16(p.samples[4*i:], uint16(v))
			le.PutUint16(p.samples[4*i+2:], uint16(v/2))
		}
		return p
	}
	dir := t.TempDir()
	o := options{previous: filepath.Join(dir, "dub.wav"), reference: filepath.Join(dir, "source.wav"), output: filepath.Join(dir, "result.wav"), text: "Первая. Вторая.", english: "First. Second."}
	baseline := wave(false)
	if err := writePCM(o.previous, baseline); err != nil {
		t.Fatal(err)
	}
	if err := writePCM(o.reference, wave(true)); err != nil {
		t.Fatal(err)
	}
	o.transferPitch = true
	if err := render(context.Background(), o, &recorder{}); err != nil {
		t.Fatal(err)
	}
	got, err := readWave(o.output)
	if err != nil {
		t.Fatal(err)
	}
	if got.frames() != baseline.frames() || got.channels != 2 || got.rate != rate {
		t.Fatal("изменился формат WAV")
	}
	quiet := span{rate * 81 / 100, rate * 119 / 100}
	if !bytes.Equal(got.samples[quiet.start*4:quiet.end*4], baseline.samples[quiet.start*4:quiet.end*4]) {
		t.Fatal("изменилась пауза")
	}
	count := func(begin int) int {
		n := 0
		for i := begin; i < begin+rate/2; i++ {
			if int16(le.Uint16(got.samples[i*4:])) <= 0 && int16(le.Uint16(got.samples[(i+1)*4:])) > 0 {
				n++
			}
		}
		return n
	}
	if high, low := count(rate/10), count(13*rate/10); high <= 85 || low >= 75 {
		t.Fatalf("ожидался подъём и спад: %d и %d периодов", high, low)
	}
	for i := range got.frames() {
		a := int(int16(le.Uint16(got.samples[4*i:])))
		b := int(int16(le.Uint16(got.samples[4*i+2:])))
		if math.Abs(float64(a-2*b)) > 4 {
			t.Fatalf("нарушено соотношение каналов на отсчёте %d", i)
		}
	}
	o.transferPitch = false
	if err := render(context.Background(), o, &recorder{}); err != nil {
		t.Fatal(err)
	}
	got, err = readWave(o.output)
	if err != nil {
		t.Fatal(err)
	}
	if high, low := count(rate/10), count(13*rate/10); high != 80 || low != 80 {
		t.Fatalf("по умолчанию ожидается исходная высота голоса: %d и %d периодов", high, low)
	}
	o.noIntonation = true
	if err := render(context.Background(), o, &recorder{}); err != nil {
		t.Fatal(err)
	}
	dry, err := readWave(o.output)
	if err != nil || !bytes.Equal(dry.samples, baseline.samples) {
		t.Fatal("изменился базовый вариант", err)
	}
}
