package dub

import (
	"context"
	"math"
	"slices"
)

// Окно 20 мс. Сумма энергий сохраняет чувствительность и для противофазного стерео.
// Частота переходов через ноль помогает сохранить окончания шипящих согласных.
func tailWindow(p pcm16, center, hop int) (db, crossingsPerSecond float64) {
	first, end := center-2*hop, center+2*hop
	lo, hi := max(0, first), min(p.frames(), end)
	var power float64
	crossings := 0
	for ch := range p.channels {
		var prev int16
		for i := lo; i < hi; i++ {
			v := int16(le.Uint16(p.samples[2*(i*p.channels+ch):]))
			power += float64(v) * float64(v)
			if i > first && (prev < 0) != (v < 0) {
				crossings++
			}
			prev = v
		}
		if hi < end && prev < 0 {
			crossings++
		}
	}
	power /= float64(4*hop*p.channels) * 32768 * 32768
	return 10 * math.Log10(1e-12+power), float64(crossings) * float64(p.rate) / float64((4*hop-1)*p.channels)
}

func softenTails(ctx context.Context, p pcm16) error {
	hop := max(1, p.rate/200)
	n := (p.frames() + hop - 1) / hop
	levels := make([]float64, n)
	sibilant := make([]bool, n)
	for i := range levels {
		if err := ctx.Err(); err != nil {
			return err
		}
		level, crossings := tailWindow(p, i*hop, hop)
		levels[i] = level
		sibilant[i] = crossings > 6720 && level > -45
	}
	// До 5 дБ ослабления только при спаде после более громкого звука.
	// Опережение 20 мс открывает громкость перед следующим слогом.
	cut := make([]float64, n)
	var reduction float64
	for i := range cut {
		recent := slices.Max(levels[max(0, i-34) : i+1])
		ahead := slices.Max(levels[i:min(n, i+5)])
		target := max(0., min(5., (-29-ahead)*0.43, (recent-ahead-7)*0.55))
		if sibilant[i] {
			target *= 0.35
		}
		speed := 0.65
		if target > reduction {
			speed = 0.25
		}
		reduction += (target - reduction) * speed
		cut[i] = reduction
	}
	// Единая плавная огибающая для всех каналов меняет только уровень сигнала.
	for i, db := range cut {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := cut[min(n-1, i+1)]
		if max(db, next) < 0.00001 {
			continue
		}
		gain := math.Pow(10, -db/20)
		step := math.Pow(10, (db-next)/(20*float64(hop)))
		for frame := i * hop; frame < min(p.frames(), (i+1)*hop); frame++ {
			for ch := range p.channels {
				b := p.samples[2*(frame*p.channels+ch):]
				v := float64(int16(le.Uint16(b)))
				le.PutUint16(b, uint16(int16(math.RoundToEven(v*gain))))
			}
			gain *= step
		}
	}
	return nil
}
