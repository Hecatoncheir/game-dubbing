package dub

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"game-dubbing/internal/activity"
)

// Все позиции относятся к отсчётам на канал при частоте оригинала.
type span struct{ start, end int }

func (s span) length() int { return s.end - s.start }

type phrasing struct {
	speech span
	pauses []span
}

func detectPhrasing(ctx context.Context, path string, frames, rate int) (phrasing, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", path, "-map", "0:a:0", "-af", "asetpts=PTS-STARTPTS,silencedetect=noise=-38dB:d=0.075,ametadata=mode=print:file=-", "-f", "null", "-")
	cmd.Stderr = activity.Stderr(ctx)
	data, err := cmd.Output()
	if err != nil {
		return phrasing{}, fmt.Errorf("измерение пауз: %w", err)
	}
	p := phrasing{speech: span{0, frames}}
	start := -1
	addGap := func(end int) {
		if start == 0 {
			p.speech.start = end
		} else if end == frames {
			p.speech.end = start
		} else if end-start >= rate*16/100 {
			p.pauses = append(p.pauses, span{start, end})
		}
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || (key != "lavfi.silence_start" && key != "lavfi.silence_end") {
			continue
		}
		t, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return p, err
		}
		frame := max(0, min(frames, int(math.Round(t*float64(rate)))))
		if key == "lavfi.silence_start" {
			start = frame
		} else if start >= 0 {
			addGap(frame)
			start = -1
		}
	}
	if start >= 0 {
		addGap(frames)
	}
	return p, nil
}

var clauseBreaks = regexp.MustCompile(`[.!?…;:,]+|\s+[—–-]\s+`)

// Относительные границы смысловых частей. Длина текста лишь подсказывает,
// среди каких акустических пауз искать границу.
func clauseBreakPositions(text string) []float64 {
	var counts []float64
	total := 0.
	for _, part := range clauseBreaks.Split(text, -1) {
		count := 0
		for _, c := range part {
			if unicode.IsLetter(c) {
				count++
			}
		}
		if count > 0 {
			total += float64(count)
			counts = append(counts, total)
		}
	}
	if len(counts) < 2 {
		return nil
	}
	cuts := counts[:len(counts)-1]
	for i := range cuts {
		cuts[i] /= total
	}
	return cuts
}

func (p phrasing) phrases(cuts []float64, rate int) []span {
	var spans []span
	start := p.speech.start
	for _, cut := range cuts {
		nearest := 0.30
		var chosen span
		for _, g := range p.pauses {
			if g.start-start < rate/8 || p.speech.end-g.end < rate/8 {
				continue
			}
			fraction := float64((g.start+g.end)/2-p.speech.start) / float64(p.speech.length())
			distance := math.Abs(fraction - cut)
			if distance < nearest {
				nearest, chosen = distance, g
			}
		}
		if chosen.end == 0 {
			return nil
		}
		spans = append(spans, span{start, chosen.start})
		start = chosen.end
	}
	return append(spans, span{start, p.speech.end})
}

// Для заключительной фразы после многоточия переводчик может выбрать точку.
// Долю произнесённого текста сравниваем со временем речи за вычетом тишины.
func (p phrasing) gapNear(fraction float64, limit, minimum int) (span, bool) {
	voiced := p.speech.length()
	for _, gap := range p.pauses {
		voiced -= gap.length()
	}
	if voiced <= 0 {
		return span{}, false
	}
	bestDistance := 0.08
	var best span
	quiet := 0
	for _, gap := range p.pauses {
		pos := float64(gap.start-p.speech.start-quiet) / float64(voiced)
		quiet += gap.length()
		if gap.end > limit || gap.length() < minimum {
			continue
		}
		if d := math.Abs(pos - fraction); d < bestDistance {
			bestDistance, best = d, gap
		}
	}
	return best, best.end > best.start
}

var sentenceBreak = regexp.MustCompile(`[.!?…;]+`)

func letterCount(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

func finalEllipsisGap(original, dub phrasing, english, russian string, rate int) (span, span, bool) {
	// Берём последнее внутреннее многоточие, если после него осталось одно предложение.
	source := strings.ReplaceAll(english, "...", "…")
	at := strings.LastIndex(source, "…")
	if at < 0 {
		return span{}, span{}, false
	}
	suffix := strings.TrimRight(strings.TrimSpace(source[at+len("…"):]), ".!?…;")
	left, total := letterCount(source[:at]), letterCount(source)
	if left == 0 || left == total || sentenceBreak.MatchString(suffix) {
		return span{}, span{}, false
	}
	cut := float64(left) / float64(total)
	// С конца резервируем выраженные паузы последующих частей предложения.
	limit := original.speech.end
	tail := clauseBreakPositions(suffix)
	for i := len(tail) - 1; i >= 0; i-- {
		if gap, ok := original.gapNear(cut+(1-cut)*tail[i], limit, rate/2); ok {
			limit = gap.start
		}
	}
	orig, ok := original.gapNear(cut, limit, rate/2)
	if !ok {
		return span{}, span{}, false
	}
	ruTotal := letterCount(russian)
	nearest := 0.08
	var position float64
	if ruTotal > 0 {
		for _, mark := range sentenceBreak.FindAllStringIndex(russian, -1) {
			n := letterCount(russian[:mark[0]])
			if n == 0 || n == ruTotal {
				continue
			}
			frac := float64(n) / float64(ruTotal)
			if d := math.Abs(frac - cut); d < nearest {
				nearest, position = d, frac
			}
		}
	}
	if position == 0 {
		return span{}, span{}, false
	}
	gap, ok := dub.gapNear(position, dub.speech.end, rate*16/100)
	return orig, gap, ok
}

func matchPhrases(original, dub phrasing, english, russian string, rate int) ([]span, []span) {
	a, b := clauseBreakPositions(english), clauseBreakPositions(russian)
	if english == "" {
		a = b
	}
	if len(a) == len(b) && len(b) > 0 {
		src, dst := dub.phrases(b, rate), original.phrases(a, rate)
		if len(src) > 0 && len(dst) > 0 {
			return src, dst
		}
	}
	// Внутри одной фразы также может быть выразительная пауза без знака препинания.
	if len(a)+len(b) == 0 && len(original.pauses) == len(dub.pauses) && len(dub.pauses) > 0 {
		var cuts []float64
		for _, g := range dub.pauses {
			cuts = append(cuts, float64((g.start+g.end)/2-dub.speech.start)/float64(dub.speech.length()))
		}
		src, dst := dub.phrases(cuts, rate), original.phrases(cuts, rate)
		if len(src) > 0 && len(dst) > 0 {
			return src, dst
		}
	}
	return []span{dub.speech}, []span{original.speech}
}

// Сохраняем суммарное время речи и длительности пауз. Если перевод одной части
// намного короче, перераспределяем время между частями, ограничивая местную растяжку.
func balanceSpeech(src, dst []span) []int {
	native, budget := 0, 0
	for i := range src {
		native += src[i].length()
		budget += dst[i].length()
	}
	ratio := float64(budget) / float64(native)
	// В особенно тесном или длинном окне оставляем запас для локального темпа.
	low, high := min(0.8, ratio*0.9), max(1.25, ratio*1.1)
	a, b := -float64(budget), high
	length := func(i int, shift float64) float64 {
		n := float64(src[i].length())
		return max(low*n, min(high*n, float64(dst[i].length())+shift*n))
	}
	for k := 0; k < 52; k++ {
		m := (a + b) / 2
		total := 0.
		for i := range src {
			total += length(i, m)
		}
		if total < float64(budget) {
			a = m
		} else {
			b = m
		}
	}
	sizes := make([]int, len(src))
	sum, rounded := 0., 0
	for i := range sizes {
		sum += length(i, b)
		n := int(math.Round(sum))
		sizes[i] = max(1, min(n-rounded, budget-rounded-(len(sizes)-1-i)))
		rounded += sizes[i]
	}
	sizes[len(sizes)-1] += budget - rounded
	return sizes
}

func writePCM(path string, p pcm16) error {
	var h [44]byte
	copy(h[:], "RIFF")
	le.PutUint32(h[4:], uint32(36+len(p.samples)))
	copy(h[8:], "WAVEfmt ")
	le.PutUint32(h[16:], 16)
	le.PutUint16(h[20:], 1)
	le.PutUint16(h[22:], uint16(p.channels))
	le.PutUint32(h[24:], uint32(p.rate))
	le.PutUint32(h[28:], uint32(2*p.channels*p.rate))
	le.PutUint16(h[32:], uint16(2*p.channels))
	le.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	le.PutUint32(h[40:], uint32(len(p.samples)))
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = f.Write(h[:])
	if err == nil {
		_, err = f.Write(p.samples)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func readWave(path string) (pcm16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pcm16{}, err
	}
	return readPCM16(raw)
}

// Вставляем тишину перед первой фразой и в середину совпавших пауз.
// Сдвиг может только расти: каждый исходный отсчёт дубля сохраняется.
func padPhrases(src pcm16, in, out []span, frames int, matchDuration bool) pcm16 {
	stride := 2 * src.channels
	result := pcm16{src.channels, src.rate, make([]byte, frames*stride)}
	spare := frames - src.frames()
	from, shift := 0, 0
	for i := range in {
		cut := 0
		if i > 0 {
			cut = (in[i-1].end + in[i].start) / 2
		}
		copy(result.samples[(from+shift)*stride:], src.samples[from*stride:cut*stride])
		from = cut
		if matchDuration && i > 0 {
			delta := (out[i].start - out[i-1].end) - (in[i].start - in[i-1].end)
			shift = min(spare, shift+max(0, delta))
		} else {
			shift = min(spare, max(shift, out[i].start-in[i].start))
		}
	}
	copy(result.samples[(from+shift)*stride:], src.samples[from*stride:])
	return result
}

func fitPhrases(ctx context.Context, src pcm16, original, dub phrasing, ref wavInfo, o options, dir, output string) error {
	in, out := matchPhrases(original, dub, o.english, o.text, ref.Rate)
	partial := false
	if len(in) == 1 {
		if orig, gap, ok := finalEllipsisGap(original, dub, o.english, o.text, ref.Rate); ok {
			in = []span{{dub.speech.start, gap.start}, {gap.end, dub.speech.end}}
			out = []span{{original.speech.start, orig.start}, {orig.end, original.speech.end}}
			partial = true
			activity.Printf(ctx, "Пауза перед заключительной фразой: оригинал %.3f с, дубль до подгонки %.3f с.\n", float64(orig.length())/float64(ref.Rate), float64(gap.length())/float64(ref.Rate))
		}
	}
	if src.frames() < int(ref.Frames) {
		return writePCM(output, padPhrases(src, in, out, int(ref.Frames), partial))
	}
	// Оставляем несколько миллисекунд затухающего звука возле тихих согласных.
	for i := range in {
		in[i].start = max(0, in[i].start-ref.Rate/125)
		in[i].end = min(src.frames(), in[i].end+ref.Rate/125)
	}
	sizes := balanceSpeech(in, out)
	result := pcm16{src.channels, src.rate, make([]byte, int(ref.Frames)*2*src.channels)}
	next := out[0].start
	for i, s := range in {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i > 0 {
			next += out[i].start - out[i-1].end
		}
		take := src
		take.samples = src.samples[s.start*2*src.channels : s.end*2*src.channels]
		if sizes[i] != s.length() {
			source := filepath.Join(dir, "phrase.wav")
			fitted := filepath.Join(dir, "phrase-fit.wav")
			if err := writePCM(source, take); err != nil {
				return err
			}
			if err := o.stretch(ctx, source, fitted, s.length(), sizes[i], ref.Rate); err != nil {
				return err
			}
			var err error
			take, err = readWave(fitted)
			if err != nil {
				return err
			}
			if take.frames() != sizes[i] || take.channels != src.channels || take.rate != src.rate {
				return fmt.Errorf("неверная длина или формат части %d", i+1)
			}
		}
		copy(result.samples[next*2*src.channels:], take.samples)
		next += sizes[i]
	}
	activity.Printf(ctx, "Ритм оригинала: частей %d, начало речи %.3f с, конец %.3f с.\n", len(in), float64(out[0].start)/float64(ref.Rate), float64(next)/float64(ref.Rate))
	return writePCM(output, result)
}
