package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type chatTransport func(*http.Request) (*http.Response, error)

func (f chatTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func loadedModelResponse(vram int) *http.Response {
	body := fmt.Sprintf(`{"models":[{"name":%q,"size":100,"size_vram":%d}]}`, model, vram)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func TestTranslationRetriesInvalidContent(t *testing.T) {
	for _, tc := range []struct {
		name          string
		replies       []string
		want, problem string
	}{
		{"повтор после копии оригинала", []string{`{"translation":"Make it five."}`, `{"translation":"Давай пять."}`}, "Давай пять.", ""},
		{"повтор после неполного JSON", []string{`{}`, `{"translation":`, `{"translation":"Давай пять."}`}, "Давай пять.", ""},
		{"исчерпаны попытки", []string{`{}`, `{}`, `{"translation":"Make it five."}`}, "", "нет кириллицы"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := 0
			original := ollama
			t.Cleanup(func() { ollama = original })
			ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/api/ps" {
					return loadedModelResponse(100), nil
				}
				if i >= len(tc.replies) {
					return nil, fmt.Errorf("лишний запрос")
				}
				var payload struct {
					Messages []struct{ Content string }
					Options  struct{ Seed int }
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				if len(payload.Messages) != 2 {
					return nil, fmt.Errorf("ожидались инструкция и входные данные")
				}
				prompt := payload.Messages[1].Content
				if !strings.Contains(prompt, "Make it five.") || payload.Options.Seed != 42+i {
					return nil, fmt.Errorf("отсутствует исходник или ожидаемый seed")
				}
				if i > 0 && !strings.Contains(prompt, "Предыдущий ответ отклонён") {
					return nil, fmt.Errorf("повтор без уточнения")
				}
				body, _ := json.Marshal(map[string]any{"message": map[string]string{"content": tc.replies[i]}})
				i++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			})}
			got, err := translate(context.Background(), "Make it five.")
			if got != tc.want || (err != nil) != (tc.problem != "") || err != nil && !strings.Contains(err.Error(), tc.problem) || i != len(tc.replies) {
				t.Fatalf("результат %q, ошибка %v, запросов %d", got, err, i)
			}
		})
	}
}

func TestOfficialSubtitlePreparation(t *testing.T) {
	dir := t.TempDir()
	put := func(path, data string) {
		t.Helper()
		if err := atomicWrite(filepath.Join(dir, path), []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	put("spec.yaml", exampleSpec+"subtitles: {format: dispatch, episodes: [5]}\n")
	put("original/s/one.wav", "образец")
	p, err := readProfile(dir, "text")
	if err != nil {
		t.Fatal(err)
	}
	p.inspect(context.Background())
	if got := needed(p, "build"); got != pakReader {
		t.Fatalf("до импорта нужны только средства извлечения субтитров, получено %v", got)
	}
	const header = "source\tentry\tline_key\tcharacter\tstart_tick\tend_tick\tticks_per_second\tin_playback\ten\tru\n"
	table := func(ru string) {
		put("subtitles/episode-05.tsv", header+"FMOD\ts/one\tabc123\thero\t\t\t\t1\tMake it five.\t"+ru+"\n")
		if err := p.loadSubtitles(); err != nil {
			t.Fatal(err)
		}
		p.inspect(context.Background())
	}
	table("Давай пять.")
	original := ollama
	t.Cleanup(func() { ollama = original })
	ollama = &http.Client{Transport: chatTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("обращение к Ollama при наличии субтитра")
		return nil, nil
	})}
	l := p.Lines[0]
	prepare := func(want string) {
		t.Helper()
		if got := needed(p, "text"); got&(asr|chat) != 0 {
			t.Fatalf("лишние зависимости при наличии субтитра: %v", got)
		}
		s, err := p.prepareText(context.Background(), l, nil)
		if err != nil || !s.Translated || !s.Official {
			t.Fatal(s, err)
		}
		p.Progress.Lines[l.ID] = s
		got, err := os.ReadFile(filepath.Join(dir, "translate_text/s/one.txt"))
		if err != nil || string(got) != want+"\n" {
			t.Fatalf("текст %q, ожидалось %q, ошибка %v", got, want, err)
		}
	}
	prepare("Давай пять.")
	table("Пусть будет пять.")
	prepare("Давай пять.")
	put("translate_text/s/one.txt", " \n")
	prepare("Пусть будет пять.")
	put("translate_text/s/one.txt", "Ручная правка.\n")
	table("Пять.")
	prepare("Ручная правка.")
}
