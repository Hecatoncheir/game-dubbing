package dub

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
)

// Один файл на реплику. Контрольная сумма привязывает PCM к исходнику, тексту и голосу Vosk.
type voskPreview struct{ path, key string }

func (p *profile) preview(id, text, adaptation string, speaker int, original string) voskPreview {
	root, err := filepath.Abs(p.root)
	cache, e := os.UserCacheDir()
	if err != nil || e != nil {
		return voskPreview{}
	}
	path := filepath.Join(cache, "game-dubbing", "vosk", signature(root, id)+".pcm")
	return voskPreview{path, signature("vosk-0.9/ruaccent-tiny2.1-v1", adaptation, text, speaker, original)}
}

func (v voskPreview) digest(pcm []byte) []byte {
	h := sha256.New()
	h.Write([]byte(v.key))
	h.Write(pcm)
	return h.Sum(nil)
}

func (v voskPreview) save(samples []float32) error {
	if v.path == "" || len(samples) == 0 {
		return nil
	}
	raw := make([]byte, sha256.Size+2*len(samples))
	pcm := raw[sha256.Size:]
	for i, x := range samples {
		le.PutUint16(pcm[2*i:], uint16(int16(x*32768)))
	}
	copy(raw, v.digest(pcm))
	return atomicWrite(v.path, raw)
}

func (v voskPreview) load() []float32 {
	if v.path == "" {
		return nil
	}
	raw, err := os.ReadFile(v.path)
	if err != nil || len(raw) <= sha256.Size || len(raw)%2 != 0 {
		return nil
	}
	pcm := raw[sha256.Size:]
	if !bytes.Equal(raw[:sha256.Size], v.digest(pcm)) {
		return nil
	}
	samples := make([]float32, len(pcm)/2)
	for i := range samples {
		samples[i] = float32(int16(le.Uint16(pcm[i*2:]))) / 32768
	}
	return samples
}
