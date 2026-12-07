package dub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAdapterCorpusAndFallback(t *testing.T) {
	p := profile{root: t.TempDir(), spec: spec{Paths: gamePaths{Original: "wav", OriginalText: "txt"}, Characters: map[string]character{"hero": {Reference: "reference.wav"}}, SourceLanguage: "en"}}
	if err := os.MkdirAll(p.file("wav", ""), 0755); err != nil {
		t.Fatal(err)
	}
	wav := pcm16{rate: 8000, channels: 1, samples: make([]byte, 32000)}
	for i, id := range []string{"reference", "a", "b", "c", "episode-02/d"} {
		// b повторяет звук a, c повторяет подпись a.
		if i != 2 {
			wav.samples[0] = byte(i)
		}
		if err := os.MkdirAll(filepath.Dir(p.file("wav", id+".wav")), 0755); err != nil {
			t.Fatal(err)
		}
		if err := writePCM(p.file("wav", id+".wav"), wav); err != nil {
			t.Fatal(err)
		}
		txt := map[string]string{"a": "Hello, my friend!", "b": "Another unrelated sentence.", "c": "hello my friend", "episode-02/d": "This one differs."}[id]
		if err := atomicWrite(p.file("txt", id+".txt"), []byte(txt)); err != nil {
			t.Fatal(err)
		}
		p.Lines = append(p.Lines, lineSpec{ID: id, Character: "hero"})
	}
	p.Lines = append(p.Lines, lineSpec{ID: "missing", Character: "hero"})
	ctx := withEngine(context.Background(), cosyVoice)
	if err := p.indexCorpora(ctx); err != nil {
		t.Fatal(err)
	}
	c := p.corpora["hero"]
	// У CosyVoice разные записи одной фразы конкурируют после акустической проверки.
	if p.cosySelection("hero").Found != 5 || len(c.clips) != 3 || c.seconds != 6 || needed(&p, "lora") != 0 {
		t.Fatal(c)
	}
	if err := p.prepareAdapters(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := p.cachedAdapter("hero", c.key)
	if err != nil || s.Input != c.key || s.AdapterSHA != "" {
		t.Fatal(s, err)
	}
	if err := atomicWrite(p.file("txt", "episode-02/d.txt"), []byte("New words here.")); err != nil {
		t.Fatal(err)
	}
	if err := p.indexCorpora(ctx); err != nil {
		t.Fatal(err)
	}
	if len(p.adapters) != 0 || p.corpora["hero"].key == c.key {
		t.Fatal("не учтено изменение исходной реплики")
	}
}
func TestAdapterIntegrityAndCorpusThreshold(t *testing.T) {
	if enoughClips(23, 300) || enoughClips(40, 59.9) || !enoughClips(24, 60) {
		t.Fatal("порог выборки")
	}
	if !matchingTranscript(transcriptWords("Keep your eyes on me!"), transcriptWords("Keep yer eyes on me.")) || matchingTranscript(transcriptWords("Stay focused."), transcriptWords("Didn't even notice.")) {
		t.Fatal("сверка расшифровок")
	}
	p := profile{root: t.TempDir(), engine: qwenTTS}
	dir := p.adapterDir("hero")
	key := signature("corpus")
	a := filepath.Join(dir, key+".gguf")
	if err := atomicWrite(a, []byte("adapter")); err != nil {
		t.Fatal(err)
	}
	hash, err := fileDigest(a)
	if err != nil {
		t.Fatal(err)
	}
	s := adapterState{Input: key, Clips: 24, Seconds: 60, AdapterSHA: hash}
	raw, _ := json.Marshal(s)
	if err = atomicWrite(filepath.Join(dir, "state.json"), raw); err != nil {
		t.Fatal(err)
	}
	if got, e := p.cachedAdapter("hero", key); e != nil || got != s {
		t.Fatal(got, e)
	}
	if err = atomicWrite(a, []byte("broken")); err != nil {
		t.Fatal(err)
	}
	if got, e := p.cachedAdapter("hero", key); e != nil || got.Input != "" {
		t.Fatal("повреждённый адаптер", got, e)
	}
}
