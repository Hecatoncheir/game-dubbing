package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"game-dubbing/internal/models"
	ort "github.com/yalue/onnxruntime_go"
)

type ruAccent struct {
	session *ort.DynamicAdvancedSession
	vocab   map[string]int64
}

func openRUAccent() (*ruAccent, error) {
	root, err := models.Root()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "ruaccent", "tiny2.1")
	raw, err := os.ReadFile(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		return nil, err
	}
	var spec struct {
		Model struct{ Vocab map[string]int64 }
		Added []struct {
			Content string
			ID      int64
		} `json:"added_tokens"`
	}
	if err = json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	if spec.Model.Vocab == nil {
		return nil, fmt.Errorf("пустой словарь RUAccent")
	}
	for _, token := range spec.Added {
		spec.Model.Vocab[token.Content] = token.ID
	}
	for _, key := range []string{"[PAD]", "[UNK]", "[CLS]", "[SEP]", "<w>", "</w>"} {
		if _, ok := spec.Model.Vocab[key]; !ok {
			return nil, fmt.Errorf("в словаре RUAccent отсутствует %s", key)
		}
	}
	opts, err := speechOptions(0)
	if err != nil {
		return nil, err
	}
	defer opts.Destroy()
	session, err := ort.NewDynamicAdvancedSession(filepath.Join(dir, "model.onnx"), []string{"input_ids", "attention_mask"}, []string{"logits"}, opts)
	if err != nil {
		return nil, err
	}
	return &ruAccent{session, spec.Model.Vocab}, nil
}

var accentTokens = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+|[^\s\p{Z}\p{C}]`)

const russianVowels = "аеёиоуыэюяАЕЁИОУЫЭЮЯ"

var stressSign = regexp.MustCompile(`\+([` + russianVowels + `])`)
var acuteVowel = regexp.MustCompile(`\+?([` + russianVowels + `])\x{301}`)
var qwenWord = regexp.MustCompile(`[А-Яа-яЁё]*\+[` + russianVowels + `][А-Яа-яЁё]*|[А-Яа-яЁё]+`)

func withoutStress(s string) string { return stressSign.ReplaceAllString(s, "$1") }

// В подсказке Qwen передаём ударение одной прописной гласной.
func qwenPrompt(text string) string {
	text = strings.TrimRightFunc(text, unicode.IsSpace)
	if len(text) > 1 && strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "..") {
		text = strings.TrimSuffix(text, ".")
	}
	text = acuteVowel.ReplaceAllString(text, "+$1")
	return qwenWord.ReplaceAllStringFunc(text, func(word string) string {
		marked := withCapitalStress(word)
		before, after, ok := strings.Cut(marked, "+")
		if !ok {
			return word
		}
		r, n := utf8.DecodeRuneInString(after)
		return strings.ToLower(before) + string(unicode.ToUpper(r)) + strings.ToLower(after[n:])
	})
}

// WordPiece сохраняет регистр; продолжения слова в словаре ruBERT начинаются с ##.
func wordPieces(vocab map[string]int64, word string) []int64 {
	if id, ok := vocab[word]; ok {
		return []int64{id}
	}
	letters := []rune(word)
	if len(letters) > 100 {
		return []int64{vocab["[UNK]"]}
	}
	var ids []int64
	for start := 0; start < len(letters); {
		end := len(letters)
		for ; end > start; end-- {
			key := string(letters[start:end])
			if start > 0 {
				key = "##" + key
			}
			if id, ok := vocab[key]; ok {
				ids = append(ids, id)
				break
			}
		}
		if end == start {
			return []int64{vocab["[UNK]"]}
		}
		start = end
	}
	return ids
}

func (a *ruAccent) tokenize(s string) []int64 {
	var ids []int64
	for _, part := range accentTokens.FindAllString(s, -1) {
		ids = append(ids, wordPieces(a.vocab, part)...)
	}
	return ids
}

// Оставляем выделенное слово даже в предложении длиннее окна BERT.
func (a *ruAccent) pair(left, word, right, hypothesis []int64) []int64 {
	room := 512 - 5 - len(word) - len(hypothesis)
	nl := min(len(left), max(room/2, room-len(right)))
	nr := min(len(right), room-nl)
	ids := []int64{a.vocab["[CLS]"]}
	ids = append(ids, left[len(left)-nl:]...)
	ids = append(ids, a.vocab["<w>"])
	ids = append(ids, word...)
	ids = append(ids, a.vocab["</w>"])
	ids = append(ids, right[:nr]...)
	ids = append(ids, a.vocab["[SEP]"])
	ids = append(ids, hypothesis...)
	return append(ids, a.vocab["[SEP]"])
}

func (r *recorder) chooseStress(ctx context.Context, before, word, after string, choices []string) (string, error) {
	var err error
	if r.accent == nil {
		r.accent, err = openRUAccent()
		if err != nil {
			return "", fmt.Errorf("загрузка RUAccent: %w", err)
		}
	}
	a := r.accent
	left, right, target := a.tokenize(withoutStress(before)), a.tokenize(withoutStress(after)), a.tokenize(word)
	pairs := make([][]int64, len(choices))
	width := 0
	for i, s := range choices {
		hyp := a.tokenize(s)
		if len(hyp)+len(target) > 507 {
			return "", fmt.Errorf("слишком длинное слово для RUAccent: %s", word)
		}
		pairs[i] = a.pair(left, target, right, hyp)
		width = max(width, len(pairs[i]))
	}
	ids, mask := make([]int64, width*len(pairs)), make([]int64, width*len(pairs))
	for i, pair := range pairs {
		copy(ids[i*width:], pair)
		for j := range pair {
			mask[i*width+j] = 1
		}
	}
	n, w := int64(len(pairs)), int64(width)
	logits, err := infer(models.WithDevice(ctx, models.CPU), a.session, tensor(ids, n, w), tensor(mask, n, w))
	if err != nil {
		return "", fmt.Errorf("RUAccent, слово %q: %w", word, err)
	}
	if len(logits) != 2*len(pairs) {
		return "", fmt.Errorf("неверная размерность выхода RUAccent: %d", len(logits))
	}
	var best string
	high := math.Inf(-1)
	for i, c := range choices {
		score := float64(logits[2*i+1] - logits[2*i])
		if score > high {
			best, high = c, score
		}
	}
	return best, nil
}
