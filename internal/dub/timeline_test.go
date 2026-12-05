package dub

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func testPCM(channels int, values ...int16) []byte {
	data := make([]byte, 0, len(values)*2)
	for _, v := range values {
		data = le.AppendUint16(data, uint16(v))
	}
	raw := append([]byte("RIFF"), le.AppendUint32(nil, uint32(36+len(data)))...)
	raw = append(raw, []byte("WAVEfmt ")...)
	raw = le.AppendUint32(raw, 16)
	raw = le.AppendUint16(raw, 1)
	raw = le.AppendUint16(raw, uint16(channels))
	raw = le.AppendUint32(raw, 48000)
	raw = le.AppendUint32(raw, uint32(96000*channels))
	raw = le.AppendUint16(raw, uint16(2*channels))
	raw = le.AppendUint16(raw, 16)
	raw = append(raw, []byte("data")...)
	raw = le.AppendUint32(raw, uint32(len(data)))
	return append(raw, data...)
}

func TestMixTimeline(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("base.wav", testPCM(2, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10))
	write("first.wav", testPCM(1, 111, 20000, 21000))
	write("other.wav", testPCM(2, 25000, -4000, 13000, -15000))
	p := profile{root: dir}
	p.Paths.Original = "."
	p.Paths.Translate = "."
	off := 1
	scene := timelineSpec{Original: "base.wav", Clips: []timelineClip{{Line: "first", Start: 1, End: 3, SourceStart: &off}, {Line: "other", Start: 2, End: 4}}}
	raw, _, err := p.mixTimeline(context.Background(), scene)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(raw, testPCM(2, 1, 2, 20000, 20000, 32767, 17000, 13000, -15000, 9, 10)) {
		t.Error("ошибка в паузах, наложении, смещении или числе каналов")
	}
	scene.Clips[0].SourceStart = nil
	if _, _, err := p.mixTimeline(context.Background(), scene); err == nil {
		t.Error("нужна ошибка для дубля неверной длины")
	}
	scene.Clips[0].End = 6
	if _, _, err := p.mixTimeline(context.Background(), scene); err == nil {
		t.Error("нужна ошибка для интервала вне исходника")
	}
}
