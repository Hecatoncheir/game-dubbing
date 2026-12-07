package dub

import (
	"bytes"
	"context"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestDeliverySeparatesSpeechNoiseAndMixedLines(t *testing.T) {
	whisper := make([]voiceFrame, 110)
	voice := make([]voiceFrame, 110)
	noise := make([]voiceFrame, 110)
	for i := range whisper {
		bands := speechBands{.05, .05, .80, .05, .05}
		if (i/7)%2 == 0 {
			bands = speechBands{.05, .05, .05, .75, .10}
		}
		level := -39. + float64(i%19)
		whisper[i] = voiceFrame{db: level, bands: bands}
		voice[i] = voiceFrame{hz: 95, db: level - 14}
		noise[i] = voiceFrame{db: level, bands: speechBands{.1, .1, .3, .3, .2}}
	}
	for _, c := range []struct {
		name   string
		frames []voiceFrame
		want   deliveryMode
	}{
		{"шёпот", whisper, whisperedSpeech}, {"тихая речь", voice, ordinarySpeech}, {"шум", noise, unclearSpeech},
		{"смена подачи", append(slices.Clone(voice), whisper...), unclearSpeech}, {"два слога недостаточны", whisper[:20], unclearSpeech},
		{"тишина", []voiceFrame{{db: -120}}, unclearSpeech},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := detectDelivery(c.frames); got != c.want {
				t.Fatalf("получили %q, нужно %q", got, c.want)
			}
		})
	}
}

func TestWhisperPreservesStereoAndPauses(t *testing.T) {
	const rate = 16000
	p := pcm16{2, rate, make([]byte, 4*rate)}
	for i := 0; i < rate*3/4; i++ {
		v := int16(7000 * math.Sin(2*math.Pi*140*float64(i)/rate))
		le.PutUint16(p.samples[4*i:], uint16(v))
		le.PutUint16(p.samples[4*i+2:], uint16(v/2))
	}
	base := slices.Clone(p.samples)
	ref, dub := make([]voiceFrame, 100), make([]voiceFrame, 100)
	for i := range dub {
		ref[i].db = -32
		dub[i] = voiceFrame{db: -23, periodicity: .95}
	}
	if err := applyWhisper(context.Background(), p, ref, dub); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(base, p.samples) || !bytes.Equal(base[3*rate:], p.samples[3*rate:]) {
		t.Fatal("неверная обработка речи или пауз")
	}
	for i := 0; i < p.frames(); i++ {
		a := int(int16(le.Uint16(p.samples[i*4:])))
		b := int(int16(le.Uint16(p.samples[i*4+2:])))
		if math.Abs(float64(a-2*b)) > 3 {
			t.Fatalf("изменился баланс каналов в %d", i)
		}
	}
}

func TestWhisperReviewSurvivesInspectionAndAcceptance(t *testing.T) {
	p, item, _ := reviewFixture(t)
	s := p.Progress.Lines[item.line.ID]
	s.Delivery, s.MaxSpeed = unclearSpeech, 1
	p.Progress.Lines[item.line.ID] = s
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	if err := p.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := p.reviewItems(context.Background())
	if err != nil || len(rows) != 1 || rows[0].delivery != unclearSpeech || !strings.Contains(reviewReason(2, unclearSpeech, ""), "ускорение") {
		t.Fatal(rows, err)
	}
	if err := acceptReview(p.root, rows[0], ""); err != nil {
		t.Fatal(err)
	}
	p, err = readProfile(p.root, "status")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows, err = p.reviewItems(context.Background()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}
