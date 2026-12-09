package dub

import (
	"context"
	"fmt"
	"os"
)

// Смещения заданы в отсчётах на канал, конец интервала не включён.
type timelineClip struct {
	Line        string
	Start       int  `yaml:"start_frame"`
	End         int  `yaml:"end_frame"`
	SourceStart *int `yaml:"source_start_frame,omitempty" json:",omitempty"`
}
type timelineSpec struct {
	Original     string
	Clips        []timelineClip
	keepOriginal []timelineClip
}

func (t timelineSpec) available(has func(string) bool) timelineSpec {
	clips := t.Clips
	t.Clips = nil
	for _, c := range clips {
		if has(c.Line) {
			t.Clips = append(t.Clips, c)
		} else {
			t.keepOriginal = append(t.keepOriginal, c)
		}
	}
	return t
}

type pcm16 struct {
	channels, rate int
	samples        []byte
}

func readPCM16(raw []byte) (pcm16, error) {
	var pcm pcm16
	if len(raw) < 12 || string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return pcm, fmt.Errorf("ожидался RIFF WAVE")
	}
	for i := 12; i+8 <= len(raw); {
		size := int(le.Uint32(raw[i+4:]))
		end := i + 8 + size
		if end > len(raw) {
			return pcm, fmt.Errorf("неполный блок WAV")
		}
		block := raw[i+8 : end]
		switch string(raw[i : i+4]) {
		case "fmt ":
			if size < 16 || le.Uint16(block[14:]) != 16 {
				return pcm, fmt.Errorf("для дорожки нужен PCM 16 бит")
			}
			// FFmpeg записывает PCM высокой частоты в формате WAVEFORMATEXTENSIBLE.
			const pcmGUID = "\x01\x00\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71"
			tag := le.Uint16(block)
			if tag != 1 && !(tag == 0xfffe && size >= 40 && le.Uint16(block[16:]) >= 22 && le.Uint16(block[18:]) == 16 && string(block[24:40]) == pcmGUID) {
				return pcm, fmt.Errorf("для дорожки нужен PCM 16 бит")
			}
			pcm.channels = int(le.Uint16(block[2:]))
			pcm.rate = int(le.Uint32(block[4:]))
		case "data":
			pcm.samples = block
		}
		i = end + size%2
	}
	if pcm.channels < 1 || pcm.channels > 2 || pcm.rate < 1 || len(pcm.samples) == 0 || len(pcm.samples)%(2*pcm.channels) != 0 {
		return pcm, fmt.Errorf("неверные параметры моно- или стереодорожки")
	}
	return pcm, nil
}

func (p pcm16) frames() int { return len(p.samples) / (2 * p.channels) }

func (p pcm16) overlay(sum []int32, clip pcm16, span timelineClip) error {
	length := span.End - span.Start
	offset := 0
	if span.SourceStart != nil {
		offset = *span.SourceStart
	} else if clip.frames() != length {
		return fmt.Errorf("%s: длина дубля не соответствует интервалу", span.Line)
	}
	if offset < 0 || length <= 0 || length > clip.frames() || offset > clip.frames()-length || clip.rate != p.rate || clip.channels != 1 && clip.channels != p.channels {
		return fmt.Errorf("%s: исходный диапазон, частота или каналы дубля не соответствуют интервалу", span.Line)
	}
	for frame := 0; frame < length; frame++ {
		for ch := 0; ch < p.channels; ch++ {
			src := 2 * ((frame+offset)*clip.channels + ch%clip.channels)
			sum[(span.Start+frame)*p.channels+ch] += int32(int16(le.Uint16(clip.samples[src:])))
		}
	}
	return nil
}

func (p *profile) mixTimeline(ctx context.Context, t timelineSpec) ([]byte, int, error) {
	raw, err := os.ReadFile(p.file(p.Paths.Original, t.Original))
	if err != nil {
		return nil, 0, err
	}
	base, err := readPCM16(raw)
	if err != nil {
		return nil, 0, err
	}
	sum := make([]int32, len(base.samples)/2)
	for _, s := range t.Clips {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if s.Start < 0 || s.End <= s.Start || s.End > base.frames() {
			return nil, 0, fmt.Errorf("%s: интервал за пределами дорожки", s.Line)
		}
		data, err := os.ReadFile(p.file(p.Paths.Translate, s.Line+".wav"))
		if err != nil {
			return nil, 0, err
		}
		clip, err := readPCM16(data)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", s.Line, err)
		}
		if err = base.overlay(sum, clip, s); err != nil {
			return nil, 0, err
		}
	}
	// В общей дорожке нельзя выделить одного из наложившихся актёров.
	// Если его дубля ещё нет, в пересечении оставляем исходный звук целиком.
	for _, clip := range t.keepOriginal {
		if clip.Start < 0 || clip.End <= clip.Start || clip.End > base.frames() {
			return nil, 0, fmt.Errorf("%s: интервал за пределами дорожки", clip.Line)
		}
		for i := clip.Start * base.channels; i < clip.End*base.channels; i++ {
			sum[i] = int32(int16(le.Uint16(base.samples[2*i:])))
		}
	}
	// Между интервалами остаются исходные дыхание, паузы и эффекты.
	for _, s := range t.Clips {
		for i := s.Start * base.channels; i < s.End*base.channels; i++ {
			le.PutUint16(base.samples[2*i:], uint16(int16(max(-32768, min(32767, sum[i])))))
		}
	}
	return raw, base.channels, nil
}

func (p *profile) encodeTimeline(ctx context.Context, t timelineSpec, tmp string, quality int) (encodedVoice, error) {
	raw, channels, err := p.mixTimeline(ctx, t)
	if err != nil {
		return encodedVoice{}, err
	}
	if err = os.WriteFile(tmp, raw, 0600); err != nil {
		return encodedVoice{}, err
	}
	return encodeVorbis(ctx, tmp, quality, channels)
}
