package dub

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"slices"

	"game-dubbing/internal/activity"
)

// Анализируем речь в моно, один замер на 10 мс. Сам WAV остаётся в исходной частоте.
const pitchRate = 8000
const contourRate = 100

type voiceFrame struct {
	hz, db, periodicity float64
	bands               speechBands
}

func voiceContour(ctx context.Context, path string, analyzeBands bool) ([]voiceFrame, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", path, "-map", "0:a:0", "-ac", "1", "-af", "highpass=f=55", "-ar", "8000", "-f", "s16le", "-")
	cmd.Stderr = activity.Stderr(ctx)
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("анализ интонации: %w", err)
	}
	const hop = pitchRate / contourRate
	const window = 4 * hop
	n := len(raw) / 2
	track := make([]voiceFrame, (n+hop-1)/hop)
	var bands *bandAnalyzer
	if analyzeBands {
		bands = newBandAnalyzer(window)
	}
	var samples [window]float64
	for i := range track {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		from := max(0, i*hop-window/2)
		count := min(window, n-from)
		for j := range count {
			samples[j] = float64(int16(le.Uint16(raw[2*(from+j):]))) / 32768
		}
		track[i] = voiceEstimate(samples[:count])
		if bands != nil && track[i].db > -65 {
			track[i].bands = bands.measure(samples[:count])
		}
	}
	return track, nil
}

// Нормированная автокорреляция. Первый сильный локальный максимум даёт период,
// даже когда второй гармонический обертон громче основного тона.
func voiceEstimate(x []float64) voiceFrame {
	var power float64
	for _, s := range x {
		power += s * s
	}
	v := voiceFrame{db: 10 * math.Log10(max(1e-12, power/float64(len(x))))}
	const minLag, maxLag = 16, 133 // около 60–500 Гц
	if len(x) < 2*maxLag || v.db < -49 {
		return v
	}
	var corr [maxLag + 2]float64
	var strongest float64
	for lag := minLag - 1; lag < len(corr); lag++ {
		var xy, xx, yy float64
		for i, s := range x[lag:] {
			t := x[i]
			xy += s * t
			xx += s * s
			yy += t * t
		}
		corr[lag] = xy / math.Sqrt(max(1e-24, xx*yy))
		strongest = max(strongest, corr[lag])
	}
	v.periodicity = strongest
	threshold := max(0.74, strongest*0.92)
	for k := minLag; k <= maxLag; k++ {
		a, b, c := corr[k-1], corr[k], corr[k+1]
		if b < threshold || b <= a || b < c {
			continue
		}
		v.hz = pitchRate / (float64(k) + 0.5*(a-c)/(a-2*b+c))
		break
	}
	return v
}

type voiceChange struct{ pitch, gain float64 } // полутоны и децибелы

func median(x []float64) float64 {
	slices.Sort(x)
	return (x[(len(x)-1)/2] + x[len(x)/2]) / 2
}

func contourPhrasing(track []voiceFrame) phrasing {
	p := phrasing{}
	last := -1
	for i, v := range track {
		if v.db < -38 {
			continue
		}
		if last < 0 {
			p.speech.start = i
		} else if i-last-1 >= 16 {
			p.pauses = append(p.pauses, span{last + 1, i})
		}
		last = i
	}
	p.speech.end = last + 1
	return p
}

type voicedPoint struct {
	frame        int
	pitch, level float64
}

func voicedPoints(track []voiceFrame, part span) []voicedPoint {
	var pts []voicedPoint
	for i := part.start; i < part.end; i++ {
		v := track[i]
		if v.hz > 0 {
			pts = append(pts, voicedPoint{i, 12 * math.Log2(v.hz), v.db})
		}
	}
	return pts
}

// Сопоставляем мелодику речевых частей по доле звонкой речи внутри каждой.
// Сглаживание около 150 мс подавляет колебания отдельных периодов и слогов.
func smoothPoint(pts []voicedPoint, i int) voiceChange {
	var pitches, levels [15]float64
	n := 0
	center := pts[i].frame
	for _, p := range pts[max(0, i-7):min(len(pts), i+8)] {
		if p.frame < center-12 || p.frame > center+12 {
			continue
		}
		pitches[n], levels[n] = p.pitch, p.level
		n++
	}
	return voiceChange{median(pitches[:n]), median(levels[:n])}
}

func voiceCenter(track []voiceFrame) voiceChange {
	var pitches, levels []float64
	for _, v := range track {
		if v.hz > 0 {
			pitches = append(pitches, 12*math.Log2(v.hz))
			levels = append(levels, v.db)
		}
	}
	if len(pitches) == 0 {
		return voiceChange{}
	}
	// Средний регистр устойчив к выбросам и к двум одинаково долгим нотам.
	trimmedMean := func(x []float64) float64 {
		slices.Sort(x)
		trim := len(x) * 15 / 100
		core := x[trim : len(x)-trim]
		sum := 0.
		for _, v := range core {
			sum += v
		}
		return sum / float64(len(core))
	}
	return voiceChange{trimmedMean(pitches), trimmedMean(levels)}
}

func contourParts(original, dub []voiceFrame, english, russian string) ([]span, []span) {
	ref, dst := contourPhrasing(original), contourPhrasing(dub)
	return matchPhrases(ref, dst, english, russian, contourRate)
}
func intonationMap(original, dub []voiceFrame, in, out []span) []voiceChange {
	refCenter, dubCenter := voiceCenter(original), voiceCenter(dub)
	changes := make([]voiceChange, len(dub))
	for i, part := range in {
		src, dest := voicedPoints(original, out[i]), voicedPoints(dub, part)
		if len(src) < 8 || len(dest) < 8 || len(src)*6 < out[i].length() || len(dest)*6 < part.length() {
			continue
		}
		for j, p := range dest {
			k := int(math.Round(float64(j) * float64(len(src)-1) / float64(len(dest)-1)))
			a, b := smoothPoint(src, k), smoothPoint(dest, j)
			changes[p.frame] = voiceChange{
				max(-3.5, min(3.5, 0.70*((a.pitch-refCenter.pitch)-(b.pitch-dubCenter.pitch)))),
				max(-3.0, min(3.0, 0.45*((a.gain-refCenter.gain)-(b.gain-dubCenter.gain)))),
			}
		}
	}
	return changes
}

// Файл публикуется вызывающей стороной после успешного завершения этапа.
func finishDelivery(ctx context.Context, fitted string, o options, dir string) (string, error) {
	activity.Action(ctx, "Проверка манеры речи в оригинале")
	original, err := voiceContour(ctx, o.reference, true)
	if err != nil {
		return "", err
	}
	mode := detectDelivery(original)
	if o.forceWhisper {
		mode = whisperedSpeech
	}
	if o.delivery != nil {
		*o.delivery = mode
	}
	pcm, err := readWave(fitted)
	if err != nil {
		return "", err
	}
	if mode == unclearSpeech {
		activity.Printf(ctx, "Неясно, есть ли шёпот. Требуется прослушивание.\n")
	}
	// Если модель уже произнесла реплику шёпотом, сохраняем её естественный тембр.
	naturalWhisper := false
	if mode == whisperedSpeech && (engineFrom(ctx) == voxCPM || engineFrom(ctx) == fishS2 || engineFrom(ctx) == spero || engineFrom(ctx) == omniVoice) {
		track, err := voiceContour(ctx, fitted, true)
		if err != nil {
			return "", err
		}
		naturalWhisper = detectDelivery(track) == whisperedSpeech
	}
	if naturalWhisper || mode != whisperedSpeech && !o.transferPitch {
		activity.Action(ctx, "Естественная интонация и мягкое затухание")
		if err := softenTails(ctx, pcm); err != nil {
			return "", err
		}
		path := filepath.Join(dir, "natural.wav")
		return path, writePCM(path, pcm)
	}
	dub, err := voiceContour(ctx, fitted, false)
	if err != nil {
		return "", err
	}
	if mode == whisperedSpeech {
		if !o.forceWhisper {
			activity.Printf(ctx, "В оригинале обнаружен шёпот.\n")
		}
		activity.Action(ctx, "Озвучка шёпотом")
		if err := applyWhisper(ctx, pcm, original, dub); err != nil {
			return "", err
		}
		path := filepath.Join(dir, "whisper.wav")
		activity.Printf(ctx, "Русский дубль обработан шёпотом.\n")
		return path, writePCM(path, pcm)
	}
	activity.Action(ctx, "Перенос мелодики оригинала")
	in, out := contourParts(original, dub, o.english, o.text)
	shifts := intonationMap(original, dub, in, out)
	n, err := applyIntonation(ctx, pcm, dub, shifts)
	if err != nil {
		return "", err
	}
	if n == 0 {
		activity.Printf(ctx, "Интонация: недостаточно различимой голосовой мелодики для коррекции.\n")
		return fitted, nil
	}
	activity.Printf(ctx, "Интонация: обработано %.2f с звонкой речи.\n", float64(n)/contourRate)
	path := filepath.Join(dir, "intonation.wav")
	return path, writePCM(path, pcm)
}

func applyIntonation(ctx context.Context, pcm pcm16, dub []voiceFrame, shifts []voiceChange) (int, error) {
	n := 0
	for i := 0; i < len(dub); {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		start := i
		for i < len(dub) && dub[i].hz > 0 {
			i++
		}
		if i-start >= 6 && changeVoiced(pcm, dub, shifts, start, i) {
			n += i - start
		}
		if start == i {
			i++
		}
	}
	return n, nil
}
