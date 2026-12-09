package dub

import (
	"context"
	"fmt"
	"math"
	"slices"

	"game-dubbing/internal/activity"
)

// Длительность после удаления технической тишины, с учётом внутренних пауз.
type timingOverflow struct{ needed, budget float64 }

func (t *timingOverflow) Error() string {
	return fmt.Sprintf("нужно %.3f с, доступно %.3f с", t.needed, t.budget)
}

// Порог около −60 дБFS в любом канале защищает тихие согласные и дыхание.
func quietFrame(p pcm16, i int) bool {
	return framePeak(p, i) <= 32
}

func framePeak(p pcm16, i int) int {
	peak := 0
	for ch := range p.channels {
		v := int(int16(le.Uint16(p.samples[2*(i*p.channels+ch):])))
		peak = max(peak, v, -v)
	}
	return peak
}

// Ищем техническую тишину между коротким тихим призвуком и началом слова.
// Поиск ограничен первой речевой частью, чтобы не сдвигать смысловые паузы.
func earlyQuietGap(p pcm16, part span) span {
	limit := min(part.end, part.start+p.rate/4)
	peak := 0
	for i := part.start; i < limit; {
		if v := framePeak(p, i); v > 32 {
			peak = max(peak, v)
			i++
			continue
		}
		start := i
		for i < part.end && quietFrame(p, i) {
			i++
		}
		if i-start < p.rate*12/100 {
			continue
		}
		for j := i; j < min(part.end, i+p.rate/4); j++ {
			if framePeak(p, j) > 4*peak {
				guard := p.rate / 200
				return span{start + guard, i - guard}
			}
		}
	}
	return span{}
}

// Если при сокращении паузы пропал бы тихий звук в её середине, оставляем
// обе соседние части единым фрагментом вместе с дыханием или согласной.
func protectQuietAudio(src pcm16, in, out []span) ([]span, []span) {
	last := 0
	for i := 1; i < len(in); i++ {
		gap := phraseGap(out, i)
		start, end := in[i-1].end+gap/2, in[i].start-(gap-gap/2)
		for start < end && quietFrame(src, start) {
			start++
		}
		if start < end {
			in[last].end, out[last].end = in[i].end, out[i].end
			continue
		}
		last++
		in[last], out[last] = in[i], out[i]
	}
	return in[:last+1], out[:last+1]
}

func fitNatural(ctx context.Context, src pcm16, original, dub phrasing, ref wavInfo, o options, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ref.Frames > (1<<32-44)/int64(src.channels*2) {
		return fmt.Errorf("длительность реплики превышает предел формата WAV")
	}
	frames := int(ref.Frames)
	in, out := []span{{0, src.frames()}}, []span{{0, frames}}
	if dub.speech.length() > 0 && original.speech.length() > 0 {
		in, out = matchPhrases(original, dub, o.english, o.text, src.rate)
	}
	in, out = protectQuietAudio(src, in, out)
	first, last := 0, src.frames()
	// Детектор пауз не видит тишину короче 75 мс. Проверяем также короткие
	// поля самого PCM, в том числе если детектор считает их частью слова.
	for first < in[0].end && quietFrame(src, first) {
		first++
	}
	for last > max(first, in[len(in)-1].start) && quietFrame(src, last-1) {
		last--
	}
	if first == src.frames() {
		return fmt.Errorf("%w: в дубле нет слышимого сигнала", errUnusableTake)
	}
	if len(in) == 1 && src.frames() <= frames {
		result := pcm16{src.channels, src.rate, make([]byte, frames*2*src.channels)}
		start := min(frames-src.frames(), max(0, out[0].start-in[0].start))
		copy(result.samples[start*2*src.channels:], src.samples)
		return writePCM(o.output, result)
	}
	in[0].start = first
	in[len(in)-1].end = last
	speechFrames, available := 0, frames
	for i, part := range in {
		speechFrames += part.length()
		if i > 0 {
			available -= phraseGap(out, i)
		}
	}
	if speechFrames > available && src.frames() > frames {
		gap := earlyQuietGap(src, in[0])
		if cut := min(gap.length(), speechFrames-available); cut > 0 {
			stride := src.channels * 2
			start := gap.start + (gap.length()-cut)/2
			src.samples = slices.Concat(src.samples[:start*stride], src.samples[(start+cut)*stride:])
			in[0].end -= cut
			for i := 1; i < len(in); i++ {
				in[i].start -= cut
				in[i].end -= cut
			}
			last -= cut
			speechFrames -= cut
			activity.Printf(ctx, "Начальная тишина дубля сокращена на %.3f с до подгонки темпа.\n", float64(cut)/float64(src.rate))
		}
	}
	// По возможности оставляем до 5 мс тихого поля с каждой стороны. Само
	// защитное поле не должно вынуждать модель менять текст или ускорять речь.
	free := max(0, available-speechFrames)
	left := min(first, src.rate/200, free/2)
	right := min(src.frames()-last, src.rate/200, free-left)
	left = min(first, src.rate/200, free-right)
	in[0].start -= left
	in[len(in)-1].end += right
	out[0].start = max(0, out[0].start-left)
	speechFrames += left + right
	if speechFrames <= available || src.frames() <= frames {
		result, ok := placePauses(ctx, src, in, out, frames)
		if !ok {
			return fmt.Errorf("не удалось разместить естественный дубль в %d отсчётах", frames)
		}
		return writePCM(o.output, result)
	}
	if o.naturalOnly {
		return &timingOverflow{float64(speechFrames+frames-available) / float64(src.rate), ref.seconds()}
	}
	out[0].start = 0
	out[len(out)-1].end = frames
	if o.timing == nil {
		return writeFittedParts(ctx, src, in, out, balanceSpeech(in, out), ref, o, dir, o.output)
	}
	// В крайнем случае используем весь свободный интервал, ускоряя речевые части
	// в одинаковой пропорции. Это даёт минимальный общий коэффициент ускорения.
	sizes := make([]int, len(in))
	used, total := 0, 0
	for i, part := range in {
		total += part.length()
		end := int(math.Round(float64(total) * float64(available) / float64(speechFrames)))
		sizes[i] = max(1, min(end-used, available-used-(len(in)-1-i)))
		used += sizes[i]
	}
	return writeFittedParts(ctx, src, in, out, sizes, ref, o, dir, o.output)
}
