package dub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func testReadingFrontend() *voskText {
	v := &voskText{ids: map[string]int64{}, vocab: map[string]int64{"[CLS]": 1, "[SEP]": 2, "[UNK]": 3}}
	for _, s := range strings.Fields(". , ! ? ... - ( ) ^ $ _") {
		v.ids[s] = int64(len(v.ids) + 1)
	}
	for _, c := range "абвгдеёжзийклмнопрстуфхцчшщъыьэюя" {
		for _, sound := range guessPhones(string(c) + "е") {
			v.ids[sound] = int64(len(v.ids) + 1)
		}
		for _, sound := range guessPhones(string(c)) {
			v.ids[sound] = int64(len(v.ids) + 1)
		}
	}
	return v
}

func readingReplies(t *testing.T, replies ...string) *[]string {
	t.Helper()
	return fieldReplies(t, "reading", replies...)
}

func fieldReplies(t *testing.T, field string, replies ...string) *[]string {
	t.Helper()
	var prompts []string
	original := ollama
	t.Cleanup(func() { ollama = original })
	ollama = &http.Client{Transport: chatTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/ps" {
			return loadedModelResponse(0), nil
		}
		var payload struct {
			Messages []struct{ Content string }
			Format   struct {
				Required   []string
				Properties map[string]struct{ Pattern string }
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		if len(prompts) >= len(replies) {
			t.Fatal("лишний запрос к модели")
		}
		wantField := field
		if strings.HasPrefix(replies[len(prompts)], `{"verdict":`) {
			wantField = "verdict"
		}
		if len(payload.Messages) != 2 || !reflect.DeepEqual(payload.Format.Required, []string{wantField}) {
			t.Fatal("неожиданный запрос к модели")
		}
		if wantField == "reading" && payload.Format.Properties["reading"].Pattern != russianReading.String() {
			t.Fatal("в запросе произношения отсутствует ограничение кириллицей")
		}
		reply := replies[len(prompts)]
		prompts = append(prompts, payload.Messages[1].Content)
		data, _ := json.Marshal(map[string]any{"message": map[string]string{"content": reply}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	return &prompts
}

func TestReadingOnlyReplacesUnreadableParts(t *testing.T) {
	v := testReadingFrontend()
	prompts := readingReplies(t, `{"reading":"12,5%"}`, `{"reading":"двенадцать с половиной процентов"}`, `{"reading":"Ральфс"}`)
	const text = "Скидка 12,5% — в Ralph's!"
	const want = "Скидка двенадцать с половиной процентов — в Ральфс!"
	expected, err := v.encode(want)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := v.encodeForSpeech(context.Background(), text)
		if err != nil || !reflect.DeepEqual(got, expected) || v.readingFor(text) != want {
			t.Fatal(v.readingFor(text), err)
		}
	}
	if len(*prompts) != 3 || !strings.Contains((*prompts)[0], "⟦12,5%⟧") || !strings.Contains((*prompts)[1], "отклонён") || !strings.Contains((*prompts)[2], "⟦Ralph's⟧") {
		t.Fatal(*prompts)
	}
}

func TestReadableTextSkipsChat(t *testing.T) {
	v := testReadingFrontend()
	readingReplies(t)
	p := profile{spec: spec{Pronunciations: map[string]string{"40%": "сорок процентов"}}}
	for _, text := range []string{"Супер! Ты прирождённый мастер!", p.spokenText("Скидка 40%.")} {
		if _, err := v.encodeForSpeech(context.Background(), text); err != nil || v.readingFor(text) != text {
			t.Fatal(text, err)
		}
	}
	if _, err := v.encodeForSpeech(context.Background(), "..."); !errors.Is(err, errPronunciation) {
		t.Fatal(err)
	}
}

func TestInvalidReadingCannotReachSynthesis(t *testing.T) {
	v := testReadingFrontend()
	const text = "Осталось 25%."
	prompts := readingReplies(t, `{}`, `{"reading":"25%"}`, `{"reading":"Осталось двадцать пять процентов"}`)
	_, err := v.encodeForSpeech(context.Background(), text)
	if !errors.Is(err, errPronunciation) || !strings.Contains(err.Error(), "25%") || len(*prompts) != 3 || v.readingFor(text) != text {
		t.Fatal(err, *prompts)
	}
}

func TestAdjacentSpokenNumbers(t *testing.T) {
	v := testReadingFrontend()
	readingReplies(t, `{"reading":"два"}`, `{"reading":"плюс три"}`)
	if _, err := v.encodeForSpeech(context.Background(), "2+3"); err != nil || v.readingFor("2+3") != "два плюс три" {
		t.Fatal(v.readingFor("2+3"), err)
	}
}

func TestForeignNameReadAsOneSpan(t *testing.T) {
	v := testReadingFrontend()
	prompts := readingReplies(t, `{"reading":"Волта Вирту"}`, `{"reading":"Аркейд"}`)
	const source = "Замкнуло Volta\u00a0Virtu! Открыли Arcade."
	if _, err := v.encodeForSpeech(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	if got := v.readingFor(source); got != "Замкнуло Волта Вирту! Открыли Аркейд." {
		t.Fatal(got)
	}
	if len(*prompts) != 2 || !strings.Contains((*prompts)[0], "⟦Volta\u00a0Virtu⟧!") {
		t.Fatal(*prompts)
	}
	if _, err := v.encodeForSpeech(context.Background(), source); err != nil || len(*prompts) != 2 {
		t.Fatal(err, *prompts)
	}
}

func TestForeignNameSurvivesInvalidModelReplies(t *testing.T) {
	v := testReadingFrontend()
	prompts := readingReplies(t, `{"reading":"Volta Virtu"}`, `{"reading":"Волта"}`, `{"reading":"Замкнуло Волта Вирту Водитель потерял управление"}`)
	const source = "Замкнуло Volta Virtu! Водитель потерял управление."
	if _, err := v.encodeForSpeech(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	if got := v.readingFor(source); got != "Замкнуло Волта Вирту! Водитель потерял управление." || len(*prompts) != 3 {
		t.Fatal(got, *prompts)
	}
}

func TestForeignNameGroupsOnlyWords(t *testing.T) {
	v := testReadingFrontend()
	const source = "Volta, Virtu и 12,5%, а в Silent Hill — BBC."
	var parts []string
	for _, span := range v.unreadableParts(source) {
		parts = append(parts, source[span[0]:span[1]])
	}
	want := []string{"Volta", "Virtu", "12,5%", "Silent Hill", "BBC"}
	if !reflect.DeepEqual(parts, want) {
		t.Fatal(parts)
	}
	for name, want := range map[string]string{"Luna Nova": "Луна Нова", "BBC": "Би-би-си", "Café": "Кафе", "42%": "", "Alpha-Romeo": "Алфа-ромео"} {
		if got := transliterateName(name); got != want {
			t.Errorf("%s: %q, ожидалось %q", name, got, want)
		}
	}
}
