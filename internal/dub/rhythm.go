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

func detectPhrasing(ctx context.Context, path string, frames, rate, minPauseMS int) (phrasing, error) {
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
		} else if end-start >= rate*minPauseMS/1000 {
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
	in, out := []span{dub.speech}, []span{original.speech}
	if len(a) == len(b) && len(b) > 0 {
		src, dst := dub.phrases(b, rate), original.phrases(a, rate)
		if len(src) > 0 && len(dst) > 0 {
			in, out = src, dst
		}
	}
	if len(in) == 1 {
		if orig, gap, ok := finalEllipsisGap(original, dub, english, russian, rate); ok {
			in = []span{{dub.speech.start, gap.start}, {gap.end, dub.speech.end}}
			out = []span{{original.speech.start, orig.start}, {orig.end, original.speech.end}}
		}
	}
	if len(strings.Fields(english)) == 1 || len(strings.Fields(russian)) == 1 {
		return in, out
	}
	var src, dst []span
	for i, part := range in {
		from, to := part.start, out[i].start
		rus := pausePositions(dub.pauses, part, rate)
		orig := pausePositions(original.pauses, out[i], rate)
		for j, pause := range orig {
			k := nearestPause(rus, pause.position)
			if k < 0 || nearestPause(orig, rus[k].position) != j ||
				rus[k].start-from < rate/8 || pause.start-to < rate/8 {
				continue
			}
			src = append(src, span{from, rus[k].start})
			dst = append(dst, span{to, pause.start})
			from, to = rus[k].end, pause.end
		}
		src, dst = append(src, span{from, part.end}), append(dst, span{to, out[i].end})
	}
	return src, dst
}

type locatedPause struct {
	span
	position float64
}

// Положение внутри фразы считаем по звучащему времени, исключая тишину.
func pausePositions(pauses []span, part span, rate int) []locatedPause {
	var located []locatedPause
	quiet := 0
	for _, gap := range pauses {
		if gap.start < part.start || gap.end > part.end {
			continue
		}
		voiced := gap.start - part.start - quiet
		located = append(located, locatedPause{gap, float64(voiced)})
		quiet += gap.length()
	}
	voiced := part.length() - quiet
	usable := located[:0]
	for _, p := range located {
		if p.position >= float64(rate)/8 && float64(voiced)-p.position >= float64(rate)/8 {
			p.position /= float64(voiced)
			usable = append(usable, p)
		}
	}
	return usable
}

// Используем ближайшую паузу, только если вторая заметно дальше.
func nearestPause(pauses []locatedPause, position float64) int {
	best, second, index := 1., 1., -1
	for i, p := range pauses {
		d := math.Abs(position - p.position)
		if d < best {
			second, best, index = best, d, i
		} else if d < second {
			second = d
		}
	}
	if best > 0.085 || second-best < 0.025 {
		return -1
	}
	return index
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

// При изменении тишины оставляем её края у обоих соседних слов.
func copyQuiet(dst, source []byte, stride int) {
	n := min(len(dst), len(source))
	left := n / stride / 2 * stride
	copy(dst[:left], source[:left])
	copy(dst[len(dst)-(n-left):], source[len(source)-(n-left):])
}

func phraseGap(parts []span, i int) int { return parts[i].start - parts[i-1].end }

func logPause(ctx context.Context, i, original, before, after, rate int) {
	activity.Printf(ctx, "Пауза %d · оригинал %.3f с · дубль %.3f → %.3f с\n", i, float64(original)/float64(rate), float64(before)/float64(rate), float64(after)/float64(rate))
}

// Размещаем речь в естественном темпе. При нехватке времени делим доступную
// тишину между удлиняемыми паузами пропорционально нужной им добавке.
func placePauses(ctx context.Context, src pcm16, in, out []span, frames int) (pcm16, bool) {
	available, desired, common := frames, 0, 0
	for i, part := range in {
		available -= part.length()
		if i > 0 {
			want := phraseGap(out, i)
			desired += want
			common += min(want, phraseGap(in, i))
		}
	}
	if available < common || (src.frames() > frames && available < desired) {
		return pcm16{}, false
	}
	stride := 2 * src.channels
	result := pcm16{src.channels, src.rate, make([]byte, frames*stride)}
	pos := min(out[0].start, max(0, available-desired))
	copyQuiet(result.samples[:pos*stride], src.samples[:in[0].start*stride], stride)
	extra, allocated := 0, 0
	for i, part := range in {
		if i > 0 {
			before, want := phraseGap(in, i), phraseGap(out, i)
			gap := want
			if desired > available {
				base := min(before, want)
				extra += want - base
				total := int(math.Round(float64(extra) / float64(desired-common) * float64(available-common)))
				gap, allocated = base+total-allocated, total
			}
			copyQuiet(result.samples[pos*stride:(pos+gap)*stride], src.samples[in[i-1].end*stride:part.start*stride], stride)
			logPause(ctx, i, want, before, gap, src.rate)
			pos += gap
		}
		copy(result.samples[pos*stride:], src.samples[part.start*stride:part.end*stride])
		pos += part.length()
	}
	copyQuiet(result.samples[pos*stride:], src.samples[in[len(in)-1].end*stride:], stride)
	return result, true
}

func fitPhrases(ctx context.Context, src pcm16, original, dub phrasing, ref wavInfo, o options, dir, output string) error {
	in, out := matchPhrases(original, dub, o.english, o.text, ref.Rate)
	frames := int(ref.Frames)
	if len(in) > 1 {
		if result, ok := placePauses(ctx, src, in, out, frames); ok {
			return writePCM(output, result)
		}
	} else if src.frames() <= frames {
		stride := 2 * src.channels
		result := pcm16{src.channels, src.rate, make([]byte, frames*stride)}
		shift := min(frames-src.frames(), max(0, out[0].start-in[0].start))
		copy(result.samples[shift*stride:], src.samples)
		return writePCM(output, result)
	}
	// Оставляем несколько миллисекунд затухающего звука возле тихих согласных.
	if len(in) == 1 {
		in[0].start = max(0, in[0].start-ref.Rate/125)
		in[0].end = min(src.frames(), in[0].end+ref.Rate/125)
	}
	return writeFittedParts(ctx, src, in, out, balanceSpeech(in, out), ref, o, dir, output)
}

func writeFittedParts(ctx context.Context, src pcm16, in, out []span, sizes []int, ref wavInfo, o options, dir, output string) error {
	result := pcm16{src.channels, src.rate, make([]byte, int(ref.Frames)*2*src.channels)}
	next := out[0].start
	for i, s := range in {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i > 0 {
			gap := phraseGap(out, i)
			stride := 2 * src.channels
			copyQuiet(result.samples[next*stride:(next+gap)*stride], src.samples[in[i-1].end*stride:s.start*stride], stride)
			logPause(ctx, i, gap, phraseGap(in, i), gap, ref.Rate)
			next += gap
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
