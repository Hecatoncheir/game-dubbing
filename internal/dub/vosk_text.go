package dub

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type pronunciation struct {
	prob   float64
	phones string
}

type voskText struct {
	accents    map[string]uint8
	ids        map[string]int64
	vocab      map[string]int64
	dictionary map[string]pronunciation
	variants   map[string]map[string]pronunciation

	readings map[string]string
}

func scanFile(path string, consume func(string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if err := consume(scanner.Text()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return scanner.Err()
}

func loadVoskText(dir string) (*voskText, error) {
	cfg, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return nil, err
	}
	var config struct {
		Phones map[string]int64 `json:"phoneme_id_map"`
		Type   string           `json:"model_type"`
		Audio  struct {
			Rate int `json:"sample_rate"`
		} `json:"audio"`
	}
	if err = json.Unmarshal(cfg, &config); err != nil {
		return nil, err
	}
	if config.Type != "multistream_v1" || config.Audio.Rate != voiceRate {
		return nil, fmt.Errorf("неподходящая конфигурация Vosk %q", config.Type)
	}
	v := &voskText{ids: config.Phones, vocab: make(map[string]int64), dictionary: make(map[string]pronunciation), variants: make(map[string]map[string]pronunciation)}
	var line int64
	err = scanFile(filepath.Join(dir, "bert", "vocab.txt"), func(s string) error {
		v.vocab[s] = line
		line++
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, s := range []string{"[CLS]", "[SEP]", "[UNK]"} {
		if _, ok := v.vocab[s]; !ok {
			return nil, fmt.Errorf("в словаре BERT отсутствует %s", s)
		}
	}
	err = scanFile(filepath.Join(dir, "dictionary"), func(s string) error {
		word, rest, ok := strings.Cut(s, " ")
		p, phones, found := strings.Cut(rest, " ")
		if !ok || !found {
			return fmt.Errorf("некорректная запись словаря %q", s)
		}
		prob, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return err
		}
		v.addPronunciation(word, pronunciation{prob, phones})
		return nil
	})
	return v, err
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

var textUnits = regexp.MustCompile(`\.\.\.|[\p{L}\p{M}\p{N}+]+(?:-[\p{L}\p{M}\p{N}+]+)*|\s+|.`)
var normalizePunctuation = strings.NewReplacer("—", "-", "–", "-", "«", "\"", "»", "\"", "“", "\"", "”", "\"", "…", "...", "\u00a0", " ")

type phone struct {
	sound string
	punct []string
	quote int64
	word  int
}

type voskSequence struct {
	tokens   []int64
	features []int64
	anchors  []int
}

func (v *voskText) encode(text string) (voskSequence, error) {
	var seq voskSequence
	seq.tokens = []int64{v.vocab["[CLS]"]}
	wordRows := []int{0}
	phones := []phone{{sound: "^"}}
	var punct []string
	var quote int64
	text = acuteVowel.ReplaceAllString(text, "+$1")
	for _, s := range textUnits.FindAllString(normalizePunctuation.Replace(strings.TrimSpace(text)), -1) {
		if strings.TrimSpace(s) == "" {
			phones = append(phones, phone{" ", punct, quote, len(wordRows)})
			punct = nil
			continue
		}
		row := len(seq.tokens)
		clean := strings.ReplaceAll(s, "+", "")
		for _, part := range bertUnits.FindAllString(clean, -1) {
			seq.tokens = append(seq.tokens, wordPieces(v.vocab, part)...)
		}
		if s == "\"" {
			quote = 1 - quote
			continue
		}
		if _, ok := v.ids[s]; ok && (s == "..." || strings.Contains(".,!?;:-()'", s)) {
			punct = append(punct, s)
			continue
		}
		// Словарь хранит произношение целого слова, в том числе слов с дефисом.
		word := strings.ToLower(withCapitalStress(s))
		entry := v.dictionary[word]
		if strings.Contains(word, "+") {
			plain := strings.ReplaceAll(word, "+", "")
			if best := v.dictionary[plain]; markedStress(plain, best.phones) == word {
				entry = best
			} else if explicit, ok := v.variants[plain][word]; ok {
				entry = explicit
			}
		}
		sounds := strings.Fields(entry.phones)
		if len(sounds) == 0 {
			sounds = guessPhones(word)
		}
		if len(sounds) == 0 || len(seq.tokens) == row {
			return seq, fmt.Errorf("%w: %q", errPronunciation, s)
		}
		for _, sound := range sounds {
			if _, ok := v.ids[sound]; !ok {
				return seq, fmt.Errorf("%w: %q в слове %q", errPronunciation, sound, s)
			}
			phones = append(phones, phone{sound: sound, quote: quote, word: len(wordRows)})
		}
		wordRows = append(wordRows, row)
		punct = nil
	}
	if len(wordRows) == 1 {
		return seq, fmt.Errorf("%w: реплика пуста", errPronunciation)
	}
	phones = append(phones, phone{" ", punct, quote, len(wordRows)}, phone{sound: "$", word: len(wordRows)})
	wordRows = append(wordRows, len(seq.tokens))
	seq.tokens = append(seq.tokens, v.vocab["[SEP]"])
	n := len(phones)
	seq.anchors = make([]int, n)
	seq.features = make([]int64, 5*n)
	last, sentence := v.ids[" "], v.ids[" "]
	for i := n - 1; i >= 0; i-- {
		p := phones[i]
		current := v.ids["_"]
		if len(p.punct) > 0 {
			current = v.ids[p.punct[0]]
			last = current
			for _, mark := range []string{"...", ".", "!", "?", "-"} {
				if slices.Contains(p.punct, mark) {
					sentence = v.ids[mark]
					break
				}
			}
		}
		seq.anchors[i] = wordRows[p.word]
		for channel, id := range []int64{v.ids[p.sound], current, p.quote, last, sentence} {
			seq.features[channel*n+i] = id
		}
	}
	return seq, nil
}

var bertUnits = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+|.`)

var consonants = map[rune]string{'б': "b", 'в': "v", 'г': "g", 'д': "d", 'з': "z", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'п': "p", 'р': "r", 'с': "s", 'т': "t", 'ф': "f", 'х': "h"}
var fixedSounds = map[rune]string{'ж': "zh", 'ц': "c", 'ч': "ch", 'ш': "sh", 'щ': "sch", 'й': "j"}
var vowels = map[rune]string{'а': "a", 'я': "a", 'у': "u", 'ю': "u", 'о': "o", 'ё': "o", 'э': "e", 'е': "e", 'и': "i", 'ы': "y"}

// Для слов вне словаря Vosk использует побуквенные правила; + перед гласной задаёт ударение.
func guessPhones(word string) []string {
	letters := []rune(strings.ReplaceAll(word, "+", "") + "#")
	stressed := map[int]bool{}
	position := 0
	for _, r := range word {
		if r == '+' {
			stressed[position] = true
		} else {
			position++
		}
	}
	var out []string
	prev := '#'
	for i, r := range letters[:len(letters)-1] {
		switch {
		case consonants[r] != "":
			phoneme := consonants[r]
			if strings.ContainsRune("яёюиье", letters[i+1]) {
				phoneme += "j"
			}
			out = append(out, phoneme)
		case fixedSounds[r] != "":
			out = append(out, fixedSounds[r])
		case vowels[r] != "":
			if strings.ContainsRune("#ъьаяоёуюэеиы-", prev) && strings.ContainsRune("яюеё", r) {
				out = append(out, "j")
			}
			stress := "0"
			if stressed[i] {
				stress = "1"
			}
			out = append(out, vowels[r]+stress)
		case unicode.In(r, unicode.Latin):
			// Латинские b, s и др. совпадают с кодами фонем, но не задают чтение слова.
			return nil
		case !strings.ContainsRune("ъь-", r) && !unicode.Is(unicode.Mn, r):
			out = append(out, string(r))
		}
		prev = r
	}
	return out
}
