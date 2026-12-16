package poe2

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Смещения в строке DATC64. В двух таблицах NPC запись содержит массив путей.
type schema struct {
	name        string
	width, text int
}

var tables = []schema{{"charactertextaudio", 40, 8}, {"npctalkdialoguetextaudio", 304, 24}, {"npctextaudio", 143, 24}}

type table struct {
	schema
	count       int
	rows, extra []byte
}

func readTable(file string, s schema) (table, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return table{}, err
	}
	if len(b) < 12 {
		return table{}, fmt.Errorf("обрезана таблица %s", s.name)
	}
	n := int(le.Uint32(b))
	if n < 1 || n > (len(b)-12)/s.width {
		return table{}, fmt.Errorf("неверный размер %s", s.name)
	}
	end := 4 + n*s.width
	if le.Uint64(b[end:]) != 0xbbbbbbbbbbbbbbbb {
		return table{}, fmt.Errorf("изменилась схема %s", s.name)
	}
	return table{s, n, b[4:end], b[end:]}, nil
}

func (t table) str(pos uint64) (string, error) {
	var chars []uint16
	for pos <= uint64(len(t.extra)-2) && len(chars) < 65536 {
		c := le.Uint16(t.extra[pos:])
		if c == 0 {
			return string(utf16.Decode(chars)), nil
		}
		chars = append(chars, c)
		pos += 2
	}
	return "", fmt.Errorf("повреждена строка %s", t.name)
}

func (t table) audio(i int) ([]string, error) {
	row := t.rows[i*t.width:]
	if t.width == 40 {
		p, err := t.str(le.Uint64(row[16:]))
		return []string{strings.ToLower(p)}, err
	}
	n, off := le.Uint64(row[32:]), le.Uint64(row[40:])
	if n == 0 {
		return nil, nil
	}
	if n > 256 || off > uint64(len(t.extra)) || 8*n > uint64(len(t.extra))-off {
		return nil, fmt.Errorf("неверный список записей %s, строка %d", t.name, i)
	}
	names := make([]string, n)
	for j := range n {
		p, err := t.str(le.Uint64(t.extra[off+8*j:]))
		if err != nil {
			return nil, err
		}
		names[j] = strings.ToLower(p)
	}
	return names, nil
}

func (t table) field(i, k int) (string, error) {
	return t.str(le.Uint64(t.rows[i*t.width+k:]))
}

const prefix = "audio/dialogue/4.0/"

var voiceFile = regexp.MustCompile(`^audio/dialogue/4\.0/(npc|monsters|glyph|characters)/[a-z0-9_/-]+[a-z0-9_.-]*\.ogg$`)

func ValidPath(p string) bool { return path.Clean(p) == p && voiceFile.MatchString(p) }

func firstAct(p, key string) bool {
	if !ValidPath(p) || strings.Count(p, "/") < 6 {
		return false
	}
	if strings.Contains(p, "/part1/act1/") || strings.Contains(p, "/act1_lore_glyph/") {
		return true
	}
	if !strings.HasPrefix(p, prefix+"characters/") || strings.Contains(p, "wearcrownbeforethreesisters") {
		return false
	}
	if strings.Contains(p, "_gameplay/") {
		k := strings.ToLower(key)
		return strings.Contains(p, "_a1_") || strings.Contains(k, "_a1_") || strings.Contains(k, "_zombieintro_") || strings.Contains(k, "_pickuptutorial")
	}
	return strings.HasPrefix(key, "Samuel_OnInjury_") || strings.HasPrefix(key, "Prospero_Secret_") ||
		strings.HasPrefix(key, "Aoife_PostKingInTheMists_") || strings.Contains(p, "druid_aoife_convo_a1") ||
		strings.Contains(key, "_Insult_CountGeonor_")
}

type Line struct {
	Path, ID, Voice, Key, English, Russian, Female, Review string
}

func identity(p string) (string, string) {
	parts := strings.Split(p, "/")
	who := parts[5]
	if parts[3] == "characters" && parts[6] == "aoife_convo" {
		who = "aoife"
	}
	if parts[3] == "npc" || parts[3] == "monsters" {
		name := parts[6]
		who, _, _ = strings.Cut(name, "_")
		switch {
		case strings.HasPrefix(name, "thecount_corruptwolf"):
			who = "thecount_wolf"
		case strings.HasPrefix(name, "thekinginthemists"):
			who = "thekinginthemists"
		case strings.HasPrefix(name, "rustking"):
			who = "rustking"
		}
	}
	return "act-01/" + parts[3] + "/" + who + "/" + strings.TrimSuffix(path.Base(p), ".ogg"), who
}

var emphasis = strings.NewReplacer("<i>", "", "<italic>", "", "{", "", "}", "", "\u200e", "")
var alternatives = regexp.MustCompile(`(?s)^<if:MS>\{(.*?)\}\s*<elif:FS>\{(.*?)\}$`)
var latin = regexp.MustCompile("[a-zA-Z]")
var cyrillic = regexp.MustCompile("[А-Яа-яЁё]")

func clean(s string) string { return strings.Join(strings.Fields(emphasis.Replace(s)), " ") }

func (l *Line) translate(ru string) {
	male, female := ru, ru
	if m := alternatives.FindStringSubmatch(strings.TrimSpace(ru)); m != nil {
		male, female = m[1], m[2]
	}
	l.Russian, l.Female = clean(male), clean(female)
	if l.Female == l.Russian {
		l.Female = ""
	}
	switch {
	case strings.Contains(l.Path, "song/"):
		l.Review = "Песня"
	case l.English == "" || strings.ContainsAny(l.English+l.Russian+l.Female, "<>[]"):
		l.Review = "Пустая реплика или неизвестная разметка"
	case strings.HasPrefix(l.Path, prefix+"characters/") && l.English == l.Russian:
		l.Russian = ""
	case !cyrillic.MatchString(l.Russian) || latin.MatchString(l.Russian+l.Female):
		l.Review = "Проверить язык"
	}
}

func splitText(key, s string, n int) []string {
	a := strings.Split(s, "<continue>")
	// В одной локализованной сцене Самуэля склеены два предложения.
	if key == "Samuel_OnInjury_B1" && n == 3 && len(a) == 2 {
		left, right, ok := strings.Cut(a[0], ". ")
		if ok {
			return []string{left + ".", right, a[1]}
		}
	}
	return a
}

func addParts(out map[string]Line, key string, paths []string, en, ru string) {
	if strings.HasPrefix(en, "[OLD AUDIO]") {
		return
	}
	left, right := splitText(key, en, len(paths)), splitText(key, ru, len(paths))
	for j, p := range paths {
		if !firstAct(p, key) {
			continue
		}
		id, voice := identity(p)
		l := Line{Path: p, ID: id, Voice: voice, Key: key}
		if len(left) != len(paths) || len(right) != len(paths) {
			l.Review = "Число частей текста и записей различается"
		} else {
			l.English = clean(left[j])
			l.translate(right[j])
		}
		if old, ok := out[p]; ok {
			if !strings.EqualFold(old.English, l.English) || !strings.EqualFold(old.Russian, l.Russian) || !strings.EqualFold(old.Female, l.Female) || old.Review != l.Review {
				old.Review = "Несколько текстов для одной записи"
				out[p] = old
			}
			continue
		}
		out[p] = l
	}
}

func collect(out map[string]Line, en, ru table) error {
	if en.count != ru.count {
		return fmt.Errorf("различаются размеры локализаций %s", en.name)
	}
	for i := range en.count {
		paths, err := en.audio(i)
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			continue
		}
		key, err := en.field(i, 0)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(paths, func(p string) bool { return firstAct(p, key) }) {
			continue
		}
		other, err := ru.audio(i)
		if err != nil {
			return err
		}
		k, err := ru.field(i, 0)
		if err != nil {
			return err
		}
		if k != key || !slices.Equal(paths, other) {
			return fmt.Errorf("не совпали ключ или пути %s, строка %d", en.name, i)
		}
		a, err := en.field(i, en.text)
		if err != nil {
			return err
		}
		b, err := ru.field(i, ru.text)
		if err != nil {
			return err
		}
		addParts(out, key, paths, a, b)
	}
	return nil
}

// Dialogue связывает локализацию с исходной записью до извлечения звука.
func (x *Index) Dialogue(ctx context.Context, game, tmp string) ([]Line, error) {
	var paths []string
	for _, s := range tables {
		paths = append(paths, "data/balance/"+s.name+".datc64", "data/balance/russian/"+s.name+".datc64")
	}
	if err := x.Extract(ctx, game, tmp, paths); err != nil {
		return nil, err
	}
	out := map[string]Line{}
	for i, s := range tables {
		a, err := readTable(filepath.Join(tmp, strconv.Itoa(2*i)), s)
		if err != nil {
			return nil, err
		}
		b, err := readTable(filepath.Join(tmp, strconv.Itoa(2*i+1)), s)
		if err != nil {
			return nil, err
		}
		if err = collect(out, a, b); err != nil {
			return nil, err
		}
	}
	result := make([]Line, 0, len(out))
	for _, l := range out {
		result = append(result, l)
	}
	slices.SortFunc(result, func(a, b Line) int { return strings.Compare(a.Path, b.Path) })
	return result, nil
}
