package dub

import "math"

// Метки периодов ставим на пики одной полярности. У стереодубля оба канала
// получают одни и те же метки, чтобы сохранить их взаимную фазу.
func pitchMarks(p pcm16, track []voiceFrame, lo, hi int) []int {
	sample := func(i int, ch int) float64 { return float64(int16(le.Uint16(p.samples[2*(i*p.channels+ch):]))) }
	period := func(i int) int {
		f := track[min(len(track)-1, i*contourRate/p.rate)].hz
		return max(2, int(math.Round(float64(p.rate)/max(60, f))))
	}
	var peak float64
	channel, first := 0, lo
	for i := lo; i < min(hi, lo+period(lo)); i++ {
		for ch := range p.channels {
			v := sample(i, ch)
			if math.Abs(v) > math.Abs(peak) {
				first, channel, peak = i, ch, v
			}
		}
	}
	polarity := math.Copysign(1, peak)
	marks := []int{first}
	for at := first; ; {
		step := period(at)
		center := at + step
		if center+step/6 >= hi {
			break
		}
		next := center
		for i := center - step/6; i <= center+step/6; i++ {
			if polarity*sample(i, channel) > polarity*sample(next, channel) {
				next = i
			}
		}
		marks = append(marks, next)
		at = next
	}
	return marks
}

// TD-PSOLA: размещаем окна исходного голоса с новым периодом на той же
// временной шкале. При единичном коэффициенте их центры совпадают с исходными.
func addPitchWindow(p pcm16, lo int, marks []int, index, center int, sum, weights []float64) {
	at := marks[index]
	left, right := at-marks[index-1], marks[index+1]-at
	for d := -left; d < right; d++ {
		to := center + d - lo
		if to < 0 || to >= len(weights) {
			continue
		}
		radius := right
		if d < 0 {
			radius = left
		}
		w := 0.5 + 0.5*math.Cos(math.Pi*float64(d)/float64(radius))
		weights[to] += w
		for ch := range p.channels {
			sample := int16(le.Uint16(p.samples[2*((at+d)*p.channels+ch):]))
			sum[to*p.channels+ch] += float64(sample) * w
		}
	}
}

func changeVoiced(p pcm16, track []voiceFrame, changes []voiceChange, start, end int) bool {
	var shift float64
	for _, c := range changes[start:end] {
		shift = max(shift, math.Abs(c.pitch), math.Abs(c.gain))
	}
	if shift < 0.08 {
		return false
	}
	// Округление вверх сохраняет соответствие индекса звукового кадра замеру тона.
	lo := (start*p.rate + contourRate - 1) / contourRate
	hi := min(p.frames(), (end*p.rate+contourRate-1)/contourRate)
	if hi <= lo {
		return false
	}
	marks := pitchMarks(p, track, lo, hi)
	if len(marks) < 5 {
		return false
	}
	weights := make([]float64, hi-lo)
	sum := make([]float64, len(weights)*p.channels)
	phase := 0.
	for j := 1; j < len(marks)-2; j++ {
		at, next := marks[j], marks[j+1]
		semi := changes[at*contourRate/p.rate].pitch
		cycles := math.Exp2(semi / 12)
		for phase < cycles {
			frac := phase / cycles
			index := j
			if frac >= 0.5 {
				index++
			}
			center := at + int(math.Round(frac*float64(next-at)))
			addPitchWindow(p, lo, marks, index, center, sum, weights)
			phase++
		}
		phase -= cycles
	}
	// Единый для каналов запас по пику сохраняет динамику и предотвращает перегрузку.
	peak := 32767.
	for i, w := range weights {
		if w < 0.01 {
			continue
		}
		pos := float64((lo+i)*contourRate) / float64(p.rate)
		j := min(end-1, int(pos))
		frac := pos - float64(j)
		gain := changes[j].gain + (changes[min(j+1, end-1)].gain-changes[j].gain)*frac
		scale := math.Pow(10, gain/20) / w
		for ch := range p.channels {
			k := i*p.channels + ch
			sum[k] *= scale
			peak = max(peak, math.Abs(sum[k]))
		}
	}
	headroom := 32767 / peak
	for i, w := range weights {
		if w < 0.01 {
			continue
		}
		at := lo + i
		// Плавно примешиваем обработанный звук на стыках с глухими согласными.
		edge := min(at-marks[1], marks[len(marks)-2]-at)
		wet := min(1., float64(edge)/float64(max(1, p.rate/80)))
		if wet <= 0 {
			continue
		}
		for ch := range p.channels {
			offset := 2 * (at*p.channels + ch)
			dry := float64(int16(le.Uint16(p.samples[offset:])))
			y := dry + wet*(sum[i*p.channels+ch]*headroom-dry)
			le.PutUint16(p.samples[offset:], uint16(int16(math.Round(y))))
		}
	}
	return true
}
