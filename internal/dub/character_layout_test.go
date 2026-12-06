package dub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyCharacterLayout(t *testing.T) {
	root := t.TempDir()
	put := func(path, contents string) {
		t.Helper()
		if err := atomicWrite(filepath.Join(root, path), []byte(contents)); err != nil {
			t.Fatal(err)
		}
	}
	put("spec.yaml", exampleSpec+"paths: {characters: voices}\n")
	key, weights := signature("корпус"), "веса"
	state := adapterState{Input: key, AdapterSHA: textDigest([]byte(weights)), Seconds: 80, Clips: 32}
	raw, _ := json.Marshal(state)
	put(legacyLoRA+"/hero/state.json", string(raw))
	put(legacyLoRA+"/hero/"+key+".gguf", weights)
	put(legacyLoRA+"/hero/notes.txt", "заметка")
	put("original/s/one.wav", "оригинал")
	vec := make([]float32, 256)
	vec[0] = 1
	fp, _ := json.Marshal(voicePrint{encoderSHA, textDigest([]byte("оригинал")), vec})
	put("voices/hero.json", string(fp))
	check := func(p *profile) {
		t.Helper()
		if err := p.inspect(withEngine(context.Background(), qwenTTS)); err != nil || !p.allVoicesReady() {
			t.Fatal("отпечаток не найден", err)
		}
		if s, err := p.cachedAdapter("hero", key); err != nil || s != state {
			t.Fatal("адаптер не найден", s, err)
		}
	}
	p, err := readProfile(root, "status")
	if err != nil {
		t.Fatal(err)
	}
	check(p) // Первичный просмотр в меню ещё не переносит файлы.
	if err := moveCharacterFile(p.file(legacyLoRA, "hero/"+key+".gguf"), p.file("voices/hero", key+".gguf")); err != nil {
		t.Fatal(err)
	}
	check(p) // Перезапуск между переносом весов и переносом состояния.
	for range 2 {
		p, lock, err := lockProfile(root, "lora")
		if err != nil {
			t.Fatal(err)
		}
		check(p)
		lock.Close()
	}
	for path, want := range map[string]string{
		"voices/hero/fingerprint.json": string(fp), "voices/hero/state.json": string(raw),
		"voices/hero/" + key + ".gguf": weights, legacyLoRA + "/hero/notes.txt": "заметка",
	} {
		if data, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(data) != want {
			t.Fatal(path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "voices/hero.json")); !os.IsNotExist(err) {
		t.Fatal("старый отпечаток не перенесён", err)
	}
	put("voices/hero.json", "другая версия")
	if err := p.migrateCharacterFiles(); err != nil {
		t.Fatal(err)
	}
	check(p)
	put("spec.yaml", strings.Replace(exampleSpec, "fingerprint: hero.json", "fingerprint: hero/state.json", 1))
	if _, err := readProfile(root, "build"); err == nil {
		t.Fatal("два файла голоса используют один путь")
	}
}
