package dub

import (
	"os"
	"slices"
	"testing"
)

func TestPreviewMatchesChosenAudioAndInputs(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	p := profile{root: t.TempDir()}
	v := p.preview("ep/line", "Слова", "исходник", 1, "original")
	wave := []float32{-1, -1234.0 / 32768, 0, 1234.0 / 32768, 32767.0 / 32768}
	if err := v.save(wave); err != nil {
		t.Fatal(err)
	}
	if got := v.load(); !slices.Equal(wave, got) {
		t.Fatal(got)
	}
	for _, other := range []voskPreview{p.preview("ep/line", "Правка", "исходник", 1, "original"), p.preview("ep/line", "Слова", "другая запись", 1, "original"), p.preview("ep/line", "Слова", "исходник", 2, "original"), p.preview("ep/other", "Слова", "исходник", 1, "original")} {
		if other.load() != nil {
			t.Fatal("принята неподходящая проба")
		}
	}
	f, err := os.OpenFile(v.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{77}, 32)
	if e := f.Close(); err != nil || e != nil {
		t.Fatal(err, e)
	}
	if v.load() != nil {
		t.Fatal("принята повреждённая проба")
	}
}
