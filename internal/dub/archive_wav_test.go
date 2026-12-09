package dub

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestArchiveChecksPCMChunks(t *testing.T) {
	stereo := testPCM(2, 1, 2, 3, 4)
	withMetadata := append(bytes.Clone(stereo), []byte("JUNK\x03\x00\x00\x00abc\x00")...)
	le.PutUint32(withMetadata[4:], uint32(len(withMetadata)-8))
	if err := validateArchiveWAV(context.Background(), bytes.NewReader(withMetadata), int64(len(withMetadata))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func([]byte)
	}{
		{"размер контейнера", func(b []byte) { le.PutUint32(b[4:], 2048) }},
		{"нет формата", func(b []byte) { copy(b[12:], "JUNK") }},
		{"нет данных", func(b []byte) { copy(b[36:], "JUNK") }},
		{"длина кадра", func(b []byte) { le.PutUint16(b[32:], 1) }},
		{"частота", func(b []byte) { le.PutUint32(b[24:], 0) }},
		{"неполный кадр", func(b []byte) { le.PutUint32(b[40:], 7) }},
		{"обрезанный блок", func(b []byte) { le.PutUint32(b[40:], 12) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := bytes.Clone(stereo)
			tc.edit(raw)
			if err := validateArchiveWAV(context.Background(), bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, errInvalidWAV) {
				t.Fatal(err)
			}
		})
	}
}
