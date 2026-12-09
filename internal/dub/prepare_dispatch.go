package dub

import (
	"context"
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/dispatch"
	vorbiscodec "github.com/jfreymuth/vorbis"
)

func (g preparableGame) prepareDispatch(ctx context.Context, p *profile) error {
	if err := g.prepareDispatchTexts(ctx, p); err != nil {
		return err
	}
	decoders, err := prepareDecoders(g.recipe.Headers)
	if err != nil {
		return err
	}
	for i, b := range g.recipe.Banks {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, prepareLabel, i, len(g.recipe.Banks), filepath.Base(b.File))
		if err := extractPreparedBank(ctx, g.Dir, p, b, decoders); err != nil {
			return fmt.Errorf("%s: %w", b.File, err)
		}
	}
	activity.Step(ctx, prepareLabel, len(g.recipe.Banks), len(g.recipe.Banks), "Банки готовы")
	return extractSpans(ctx, p, g.recipe.Lines)
}

func (g preparableGame) prepareDispatchTexts(ctx context.Context, p *profile) error {
	if _, err := dispatch.RepakPath(); err != nil {
		activity.Action(ctx, "Подготовка repak для чтения архивов игры")
		if err := dispatch.InstallRepak(ctx); err != nil {
			return err
		}
	}
	catalogs, err := dispatch.Catalogs(ctx, g.Dir)
	if err != nil {
		return err
	}
	refs := map[int]dispatch.References{}
	missing := 0
	for i, l := range g.recipe.Lines {
		if i%100 == 0 {
			activity.Step(ctx, "Тексты", i, len(g.recipe.Lines), l.ID)
		}
		if err := nextUnit(ctx); err != nil {
			return err
		}
		sub := l.Subtitle
		if sub == nil {
			missing++
			continue
		}
		catalog := catalogs[sub.Catalog]
		english := dispatch.SubtitlePart(catalog[0][sub.Key], sub.Part)
		if english == "" || fmt.Sprintf("%x", sha256.Sum256([]byte(english))) != sub.EnglishHash {
			return fmt.Errorf("%s: английский субтитр отличается от версии инструкции", l.ID)
		}
		russian := dispatch.SubtitlePart(catalog[1][sub.Key], sub.Part)
		if err := atomicWrite(p.file(p.Paths.OriginalText, l.ID+".txt"), []byte(english+"\n")); err != nil {
			return err
		}
		if russian == "" {
			continue
		}
		if err := atomicWrite(p.file(p.Paths.TranslateText, l.ID+".txt"), []byte(russian+"\n")); err != nil {
			return err
		}
		episode, _, _ := strings.Cut(l.ID, "/")
		ep, err := strconv.Atoi(strings.TrimPrefix(episode, "episode-"))
		if err != nil || ep < 1 || ep > 8 {
			return fmt.Errorf("неверный эпизод %s", episode)
		}
		if refs[ep] == nil {
			refs[ep] = dispatch.References{}
		}
		refs[ep][l.ID] = dispatch.Reference{Original: english, Russian: russian}
	}
	activity.Step(ctx, "Тексты", len(g.recipe.Lines), len(g.recipe.Lines), "Субтитры извлечены")
	if len(refs) == 0 {
		return nil
	}
	p.Subtitles = &subtitleSpec{Format: "dispatch", Episodes: slices.Sorted(maps.Keys(refs))}
	for _, ep := range p.Subtitles.Episodes {
		if err := dispatch.SaveReferences(p.file("subtitles", ""), ep, refs[ep]); err != nil {
			return err
		}
	}
	activity.Printf(ctx, "Подтверждён английский текст для %d из %d реплик.\n", len(g.recipe.Lines)-missing, len(g.recipe.Lines))
	return nil
}

func prepareDecoders(tables map[string][][]byte) (map[uint32]*vorbiscodec.Decoder, error) {
	decoders := map[uint32]*vorbiscodec.Decoder{}
	for key, headers := range tables {
		if len(headers) != 3 || fmt.Sprintf("%08x", crc32.ChecksumIEEE(headers[2])) != key {
			return nil, fmt.Errorf("некорректная таблица Vorbis %s", key)
		}
		d := new(vorbiscodec.Decoder)
		for _, h := range headers {
			if err := d.ReadHeader(h); err != nil {
				return nil, err
			}
		}
		if !d.HeadersRead() || d.Channels() < 1 || d.Channels() > 2 {
			return nil, fmt.Errorf("неподходящая таблица Vorbis %s", key)
		}
		decoders[crc32.ChecksumIEEE(headers[2])] = d
	}
	return decoders, nil
}

func extractPreparedBank(ctx context.Context, game string, p *profile, b prepareBank, decoders map[uint32]*vorbiscodec.Decoder) error {
	raw, err := p.originalBank(game, packedFile{Target: b.File, SourceHash: b.SHA256})
	if err != nil {
		return err
	}
	layout, err := locateBank(raw)
	if err != nil {
		return err
	}
	off := int(le.Uint32(raw[layout.table.start+4:]))
	size := int(le.Uint32(raw[layout.table.start+8:]))
	if off < layout.snd.start || off+size != len(raw) {
		return fmt.Errorf("некорректная ссылка SNDH")
	}
	bank, err := parseFSB(raw[off:])
	if err != nil {
		return err
	}
	outputs := map[string]string{}
	for name, rel := range b.Tracks {
		outputs[name] = rel
	}
	for name, id := range b.Samples {
		outputs[name] = id + ".wav"
	}
	for name, t := range b.Timelines {
		outputs[name] = t.Original
	}
	for i, s := range bank.samples {
		dst, ok := outputs[s.name]
		if !ok {
			continue
		}
		if err := nextUnit(ctx); err != nil {
			return err
		}
		end := len(bank.data)
		if i+1 < len(bank.samples) {
			end = bank.samples[i+1].offset
		}
		var d *vorbiscodec.Decoder
		for _, e := range s.extras {
			if e.kind == 11 && len(e.data) >= 4 {
				d = decoders[le.Uint32(e.data)]
			}
		}
		if d == nil {
			return fmt.Errorf("%s: отсутствует подходящая таблица Vorbis", s.name)
		}
		pcm, err := decodeSample(bank.data[s.offset:end], int(s.mode>>34), d)
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		if err = saveOriginal(p, dst, pcm); err != nil {
			return err
		}
		delete(outputs, s.name)
	}
	if len(outputs) != 0 {
		return fmt.Errorf("в банке отсутствует %d ожидаемых записей", len(outputs))
	}
	return nil
}

func decodeSample(data []byte, frames int, d *vorbiscodec.Decoder) (pcm16, error) {
	d.Clear()
	pcm := pcm16{rate: d.SampleRate(), channels: d.Channels()}
	if frames <= 0 || frames > 30*60*pcm.rate {
		return pcm, fmt.Errorf("некорректная длина записи")
	}
	want := frames * pcm.channels * 2
	pcm.samples = make([]byte, 0, want)
	buf := make([]float32, d.BufferSize())
	for len(data) >= 2 && len(pcm.samples) < want {
		n := int(le.Uint16(data))
		data = data[2:]
		if n == 0 || n == 65535 {
			break
		}
		if n > len(data) {
			return pcm, fmt.Errorf("неполный пакет Vorbis")
		}
		values, err := d.DecodeInto(data[:n], buf)
		if err != nil {
			return pcm, err
		}
		data = data[n:]
		count := min(len(values), (want-len(pcm.samples))/2)
		for _, v := range values[:count] {
			value := int16(max(-32768, min(32767, math.RoundToEven(float64(v)*32768))))
			pcm.samples = le.AppendUint16(pcm.samples, uint16(value))
		}
	}
	if len(pcm.samples) != want {
		return pcm, fmt.Errorf("ожидалось %d отсчётов, декодировано %d", frames, pcm.frames())
	}
	return pcm, nil
}
func saveOriginal(p *profile, rel string, pcm pcm16) error {
	if !localPath(rel) {
		return fmt.Errorf("некорректный путь WAV %q", rel)
	}
	dst := p.file(p.Paths.Original, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return writePCM(dst, pcm)
}

func extractSpans(ctx context.Context, p *profile, lines []prepareLine) error {
	var previous string
	var track pcm16
	for i, l := range lines {
		if l.Slice == nil && len(l.Parts) == 0 {
			continue
		}
		if err := nextUnit(ctx); err != nil {
			return err
		}
		if i%50 == 0 {
			activity.Step(ctx, "Реплики кат-сцен", i, len(lines), l.ID)
		}
		parts, frames := l.Parts, l.Frames
		if l.Slice != nil {
			parts = []sourceSpan{*l.Slice}
			frames = l.Slice.Frames
		}
		var out pcm16
		var sum []int32
		for _, s := range parts {
			if !localPath(s.Wav) {
				return fmt.Errorf("неверный путь дорожки %q", s.Wav)
			}
			if previous != s.Wav {
				var err error
				track, err = readWave(p.file(p.Paths.Original, s.Wav))
				if err != nil {
					return err
				}
				previous = s.Wav
			}
			if frames < 1 || frames > 30*60*track.rate || s.Frames <= 0 || s.Start < 0 || s.Start > track.frames()-s.Frames || s.Offset < 0 || s.Offset > frames-s.Frames {
				return fmt.Errorf("%s: интервал выходит за границы дорожки", l.ID)
			}
			if out.samples == nil {
				channels := track.channels
				if l.MixChannels != 0 {
					channels = l.MixChannels
					if channels != 1 && channels != 2 {
						return fmt.Errorf("%s: неверное число каналов", l.ID)
					}
					sum = make([]int32, channels*frames)
				}
				out = pcm16{channels, track.rate, make([]byte, 2*channels*frames)}
			}
			if sum != nil {
				span := timelineClip{Line: l.ID, Start: s.Offset, End: s.Offset + s.Frames, SourceStart: &s.Start}
				if err := out.overlay(sum, track, span); err != nil {
					return err
				}
				continue
			}
			if track.channels != out.channels || track.rate != out.rate {
				return fmt.Errorf("%s: несовместимые фрагменты", l.ID)
			}
			stride := 2 * track.channels
			copy(out.samples[s.Offset*stride:], track.samples[s.Start*stride:(s.Start+s.Frames)*stride])
		}
		for j, v := range sum {
			le.PutUint16(out.samples[2*j:], uint16(int16(max(-32768, min(32767, v)))))
		}
		if err := saveOriginal(p, l.ID+".wav", out); err != nil {
			return err
		}
	}
	activity.Step(ctx, "Реплики кат-сцен", len(lines), len(lines), "Реплики готовы")
	return nil
}
