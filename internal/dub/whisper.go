package dub

import (
	"context"
	"errors"
	"math"
	"math/rand"

	"gonum.org/v1/gonum/dsp/fourier"
)

// Шумовой вокодер использует широкую спектральную огибающую русского голоса.
// Непериодические согласные частично подмешиваются из готового дубля.
type whisperVocoder struct {
	fft                   *fourier.FFT
	window, frame, prefix []float64
	source, carrier       []complex128
	bands                 []whisperBand
	windowPower           float64
}

type whisperBand struct {
	start, end int
	gain, dry  float64
}

func newWhisperVocoder(rate int) *whisperVocoder {
	size := 256
	for size < 4096 && size*100 < rate*4 {
		size *= 2
	}
	w := hannWindow(size)
	bins := size/2 + 1
	v := &whisperVocoder{fft: fourier.NewFFT(size), window: w, frame: make([]float64, size),
		prefix: make([]float64, bins+1), source: make([]complex128, bins), carrier: make([]complex128, bins), bands: make([]whisperBand, bins)}
	for _, x := range w {
		v.windowPower += x * x
	}
	resolution := float64(rate) / float64(size)
	for j := range v.bands {
		hz := float64(j) * resolution
		// Смещаем нижние резонансы вверх и ослабляем низкие частоты шёпота.
		center := hz - 75*math.Exp(-math.Pow((hz-580)/530, 2))
		width := max(95., 75+.05*hz)
		lo := max(0, int(math.Floor((center-width)/resolution)))
		hi := min(bins, 1+int(math.Ceil((center+width)/resolution)))
		shelf := .45 + 1.3*hz*hz/(hz*hz+1000*1000)
		v.bands[j] = whisperBand{lo, max(lo+1, hi), shelf * hz / math.Hypot(hz, 135), .22 * min(1., max(0., (hz-3800)/2500))}
	}
	return v
}

func (v *whisperVocoder) analyze(x []float64, start int, bins []complex128) {
	clear(v.frame)
	for j := max(0, -start); j < min(len(v.frame), len(x)-start); j++ {
		v.frame[j] = x[start+j] * v.window[j]
	}
	v.fft.Coefficients(bins, v.frame)
}

func (v *whisperVocoder) processFrame(voice, noise []float64, start int, periodicity float64) {
	v.analyze(voice, start, v.source)
	v.analyze(noise, start, v.carrier)
	for j, z := range v.source {
		v.prefix[j+1] = v.prefix[j] + real(z)*real(z) + imag(z)*imag(z)
	}
	voicing := min(1., max(0., (periodicity-.23)/.40))
	for j, b := range v.bands {
		energy := max(0., v.prefix[b.end]-v.prefix[b.start]) / float64(b.end-b.start)
		air := v.carrier[j] * complex(math.Sqrt(energy/v.windowPower), 0)
		dry := max(b.dry, (1-voicing)*.97)
		v.source[j] = (v.source[j]*complex(dry, 0) + air*complex(math.Sqrt(1-dry*dry), 0)) * complex(b.gain, 0)
	}
	v.fft.Sequence(v.frame, v.source)
}

// Разность уровней ограничена, чтобы фон оригинала не заглушал русские слоги.
func whisperGains(original, dub []voiceFrame) []float64 {
	center := func(track []voiceFrame) float64 {
		var levels []float64
		for _, f := range track {
			if f.db > -54 {
				levels = append(levels, f.db)
			}
		}
		if len(levels) == 0 {
			return -54
		}
		return median(levels)
	}
	offset := min(3., max(-20., center(original)-center(dub)))
	gains := make([]float64, len(dub))
	for i := range gains {
		var d float64
		a, b := max(0, i-5), min(len(dub), i+6)
		for j := a; j < b; j++ {
			d += original[min(j, len(original)-1)].db - dub[j].db
		}
		local := max(-4., min(4., .35*(d/float64(b-a)-offset)))
		gains[i] = math.Pow(10, (offset+local)/20)
	}
	return gains
}

func applyWhisper(ctx context.Context, p pcm16, original, dub []voiceFrame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(dub) == 0 || len(original) == 0 {
		return errors.New("запись слишком коротка для переноса шёпота")
	}
	v := newWhisperVocoder(p.rate)
	size := len(v.window)
	hop := max(1, size/8)
	n := p.frames()
	noise := make([]float64, n)
	random := rand.New(rand.NewSource(830))
	for i := range noise {
		noise[i] = random.NormFloat64()
	}
	gains := whisperGains(original, dub)
	voice, output, weights := make([]float64, n), make([]float64, n), make([]float64, n)
	for ch := 0; ch < p.channels; ch++ {
		clear(output)
		for i := range voice {
			voice[i] = float64(int16(le.Uint16(p.samples[2*(i*p.channels+ch):])))
		}
		for start := -size / 2; start < n; start += hop {
			if err := ctx.Err(); err != nil {
				return err
			}
			center := min(len(dub)-1, (start+size/2)*contourRate/p.rate)
			v.processFrame(voice, noise, start, dub[center].periodicity)
			for j := max(0, -start); j < min(size, n-start); j++ {
				i := start + j
				output[i] += v.frame[j] * v.window[j] / float64(size)
				if ch == 0 {
					weights[i] += v.window[j] * v.window[j]
				}
			}
		}
		for i, x := range output {
			if voice[i] == 0 {
				continue
			}
			at := float64(i) * contourRate / float64(p.rate)
			k := min(len(gains)-1, int(at))
			gain := gains[k] + (at-float64(k))*(gains[min(k+1, len(gains)-1)]-gains[k])
			value := math.Round(x * gain / max(1e-8, weights[i]))
			le.PutUint16(p.samples[2*(i*p.channels+ch):], uint16(int16(max(-32768., min(32767., value)))))
		}
	}
	return ctx.Err()
}
