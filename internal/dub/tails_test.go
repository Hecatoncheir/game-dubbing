package dub

import (
	"bytes"
	"context"
	"math"
	"slices"
	"testing"
)

func TestSoftenTailsPreservesSpeechAndStereo(t *testing.T) {
	const rate = 48000
	p := pcm16{2, rate, make([]byte, 4*rate)}
	for i := range rate {
		level := 9000.
		switch {
		case i >= rate*3/4:
			level = 0
		case i >= rate/3 && i < rate/2:
			level = 400
		}
		v := int16(level * math.Sin(2*math.Pi*150*float64(i)/rate))
		le.PutUint16(p.samples[4*i:], uint16(v))
		le.PutUint16(p.samples[4*i+2:], uint16(-v))
	}
	original := slices.Clone(p.samples)
	if err := softenTails(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	for _, s := range []span{{0, rate / 3}, {rate * 6 / 10, rate}} {
		if !bytes.Equal(p.samples[4*s.start:4*s.end], original[4*s.start:4*s.end]) {
			t.Fatal("изменилась громкая речь или тишина", s)
		}
	}
	// Положительный пик затухающего звука спустя 55 мс после спада.
	i := rate/3 + 2640
	a := int16(le.Uint16(p.samples[4*i:]))
	b := int16(le.Uint16(p.samples[4*i+2:]))
	before := int16(le.Uint16(original[4*i:]))
	ratio := float64(a) / float64(before)
	if a != -b || before == 0 || ratio < 0.55 || ratio > 0.75 {
		t.Fatalf("исходный пик %d, стереоканалы %d и %d", before, a, b)
	}
}
