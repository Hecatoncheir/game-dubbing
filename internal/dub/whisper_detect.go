package dub

import (
	"math"
	"slices"

	"gonum.org/v1/gonum/dsp/fourier"
)

type deliveryMode string

const (
	ordinarySpeech  deliveryMode = ""
	whisperedSpeech deliveryMode = "whisper"
	unclearSpeech   deliveryMode = "uncertain"
)

// Доли энергии в полосах помогают отличить артикуляцию от стационарного шума.
type speechBands [5]float64

type bandAnalyzer struct {
	fft           *fourier.FFT
	window, input []float64
	bins          []complex128
}

func newBandAnalyzer(size int) *bandAnalyzer {
	return &bandAnalyzer{fourier.NewFFT(size), hannWindow(size), make([]float64, size), make([]complex128, size/2+1)}
}

func hannWindow(size int) []float64 {
	window := make([]float64, size)
	for i := range window {
		window[i] = .5 - .5*math.Cos(2*math.Pi*float64(i)/float64(size))
	}
	return window
}

func (a *bandAnalyzer) measure(samples []float64) speechBands {
	clear(a.input)
	for i, v := range samples {
		a.input[i] = v * a.window[i]
	}
	a.fft.Coefficients(a.bins, a.input)
	var bands speechBands
	var total float64
	k := 0
	limits := [5]int{450, 900, 1600, 2600, 4000}
	for i, v := range a.bins {
		hz := i * pitchRate / len(a.input)
		if hz < 75 || hz >= 4000 {
			continue
		}
		if hz >= limits[k] {
			k++
		}
		p := real(v)*real(v) + imag(v)*imag(v)
		bands[k] += p
		total += p
	}
	for i := range bands {
		bands[i] /= max(1e-20, total)
	}
	return bands
}

// Разбираем длинную реплику частями. Смена подачи требует прослушивания:
// границы русских слов могут не совпадать с английскими.
func detectDelivery(track []voiceFrame) deliveryMode {
	var levels []float64
	for _, f := range track {
		if f.db > -65 {
			levels = append(levels, f.db)
		}
	}
	if len(levels) == 0 {
		return unclearSpeech
	}
	slices.Sort(levels)
	gate := max(-65., levels[(len(levels)-1)*95/100]-25)
	var active []voiceFrame
	for _, f := range track {
		if f.db >= gate {
			active = append(active, f)
		}
	}
	blocks := (len(active) + 129) / 130 // до 1,3 с активной речи на оценку
	if blocks == 0 {
		return unclearSpeech
	}
	first := deliveryBlock(active[:len(active)/blocks])
	for i := 1; i < blocks; i++ {
		if deliveryBlock(active[len(active)*i/blocks:len(active)*(i+1)/blocks]) != first {
			return unclearSpeech
		}
	}
	return first
}

func deliveryBlock(frames []voiceFrame) deliveryMode {
	var voiced int
	var avg, squared speechBands
	levels := make([]float64, len(frames))
	for j, f := range frames {
		if f.hz > 0 {
			voiced++
		}
		levels[j] = f.db
		for i, x := range f.bands {
			avg[i] += x
			squared[i] += x * x
		}
	}
	n := float64(len(frames))
	if voiced >= 6 && float64(voiced) >= .25*n {
		return ordinarySpeech
	}
	if n < 35 || float64(voiced) > .045*n {
		return unclearSpeech
	}
	var spread float64
	for i := range avg {
		avg[i] /= n
		spread += math.Sqrt(max(0., squared[i]/n-avg[i]*avg[i]))
	}
	slices.Sort(levels)
	dynamics := levels[(len(levels)-1)*9/10] - levels[(len(levels)-1)/10]
	if dynamics >= 8 && spread >= .45 && avg[0] < .30 && avg[2]+avg[3] > .35 {
		return whisperedSpeech
	}
	return unclearSpeech
}
