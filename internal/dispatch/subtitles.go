package dispatch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/unreal"
)

var fieldNames = []string{"source", "entry", "line_key", "character", "start_tick", "end_tick", "ticks_per_second", "in_playback", "en", "ru"}
var lineName = regexp.MustCompile(`^Line_(.+)_([A-Za-z0-9]{6})$`)
var richTag = regexp.MustCompile(`<[^>]+>`)

type line struct{ ref, id, actor, en, ru string }
type catalog map[string]line
type row [10]string

func plain(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(richTag.ReplaceAllString(s, ""), "|", " ")), " ")
}

// В .po хранится путь реплики, а текущие строки взяты из поставляемых с игрой .locres.
func readCatalog(dir string) (catalog, error) {
	target := filepath.Base(dir)
	readLang := func(lang string) (map[string]string, error) {
		data, err := os.ReadFile(filepath.Join(dir, lang, target+".locres"))
		if err != nil {
			return nil, err
		}
		return unreal.Localization(data, "Line")
	}
	en, err := readLang("en")
	if err != nil {
		return nil, err
	}
	ru, err := readLang("ru")
	if err != nil {
		return nil, err
	}
	po, err := os.Open(filepath.Join(dir, "ru", target+".po"))
	if err != nil {
		return nil, err
	}
	defer po.Close()
	out := catalog{}
	scan := bufio.NewScanner(po)
	scan.Buffer(make([]byte, 4096), 4<<20)
	var refs []string
	for scan.Scan() {
		s := strings.TrimSpace(scan.Text())
		switch {
		case s == "":
			refs = nil
		case strings.HasPrefix(s, "#:"):
			for _, p := range strings.Fields(s[2:]) {
				name, _, _ := strings.Cut(filepath.Base(p), ".")
				if lineName.MatchString(name) {
					refs = append(refs, name)
				}
			}
		case strings.HasPrefix(s, `msgctxt "Line,`):
			key := strings.TrimSuffix(strings.TrimPrefix(s, `msgctxt "Line,`), `"`)
			for _, ref := range refs {
				ref = strings.ReplaceAll(ref, "-", "_")
				parts := lineName.FindStringSubmatch(ref)
				l := line{ref, parts[2], parts[1], plain(en[key]), plain(ru[key])}
				if l.en == "" && l.ru == "" {
					continue
				}
				if prev, ok := out[ref]; ok && prev != l {
					return nil, fmt.Errorf("разные строки с именем %s в %s", ref, target)
				}
				out[ref] = l
			}
		}
	}
	return out, scan.Err()
}

// Sample связывает назначение из банка FMOD с ключом официального текста.
type Sample struct {
	Line, Key, Original string
	Explicit            bool
}

// Разным именам персонажей может соответствовать один ID. В пределах эпизода
// используем короткий ID только при однозначном совпадении официального текста.
func indexIDs(lists []catalog) map[string]line {
	index := map[string]line{}
	for _, c := range lists {
		for id, l := range c {
			v, ok := index[l.id]
			if ok && (v.en != l.en || v.ru != l.ru) {
				index[l.id] = line{}
				continue
			}
			if !ok || id < v.ref {
				index[l.id] = l
			}
		}
	}
	return index
}

func sampleRows(byID map[string]line, own catalog, samples []Sample) ([]row, map[string]bool, error) {
	var rows []row
	used := map[string]bool{}
	for _, s := range samples {
		l, ok := byID[s.Key]
		if !ok {
			continue
		}
		if l.ref == "" {
			if s.Explicit {
				return nil, nil, fmt.Errorf("неоднозначный ключ локализации %s для %s", s.Key, s.Line)
			}
			continue
		}
		if s.Original != "" && s.Original != l.en {
			continue
		}
		if _, local := own[l.ref]; !local && s.Original == "" && !s.Explicit {
			continue
		}
		rows = append(rows, row{"FMOD", s.Line, l.id, l.actor, "", "", "", "1", l.en, l.ru})
		used[l.ref] = true
	}
	return rows, used, nil
}

func episodeRows(ctx context.Context, root string, episode int, catalogs map[string]catalog, samples []Sample) ([]row, error) {
	target := strconv.Itoa(100 + episode)
	own := catalogs[target]
	if len(own) == 0 {
		return nil, fmt.Errorf("отсутствуют строки локализации %s", target)
	}
	all := make([]catalog, 0, len(catalogs))
	for _, c := range catalogs {
		all = append(all, c)
	}
	byID := indexIDs(all)
	for k, v := range indexIDs([]catalog{own}) {
		byID[k] = v
	}
	lookup := func(ref string) (line, error) {
		ref = strings.ReplaceAll(ref, "-", "_")
		if l, ok := own[ref]; ok {
			return l, nil
		}
		parts := lineName.FindStringSubmatch(ref)
		if parts == nil {
			return line{}, fmt.Errorf("неверная ссылка на реплику %s", ref)
		}
		if l := byID[parts[2]]; l.ref == ref {
			return l, nil
		}
		return line{ref: ref, id: parts[2], actor: parts[1]}, nil
	}
	dir := filepath.Join(root, "Dispatch", "Plugins", "DispatchEp"+target, "Content", "Story", "Sequences")
	files, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("LS_SDN_EP%02d_*.uasset", episode)))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("не найдены кат-сцены эпизода %d в %s", episode, dir)
	}
	rows, timed, err := sampleRows(byID, own, samples)
	if err != nil {
		return nil, err
	}
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		base := strings.TrimSuffix(path, ".uasset")
		h, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(base + ".uexp")
		if err != nil {
			return nil, err
		}
		seq, err := unreal.ReadSequence(h, data, "AdHocSubtitlesSection", "Line")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", base, err)
		}
		rate := strconv.FormatFloat(float64(seq.Numerator)/float64(seq.Denominator), 'f', -1, 64)
		for _, cue := range seq.Cues {
			l, err := lookup(cue.Reference)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Base(base), err)
			}
			active := "0"
			if cue.Start < seq.End && cue.End > seq.Start {
				active = "1"
			}
			rows = append(rows, row{"Sequencer", filepath.Base(base), l.id, strings.TrimSuffix(strings.TrimPrefix(cue.Reference, "Line_"), "_"+l.id), strconv.Itoa(cue.Start), strconv.Itoa(cue.End), rate, active, l.en, l.ru})
			timed[l.ref] = true
		}
	}
	for ref, l := range own {
		if !timed[ref] {
			rows = append(rows, row{"Line", ref, l.id, l.actor, "", "", "", "", l.en, l.ru})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return slices.Compare(rows[i][:], rows[j][:]) < 0 })
	return rows, nil
}

func tableRows(data []byte) ([][]string, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = '\t'
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || !slices.Equal(rows[0], fieldNames) {
		return nil, fmt.Errorf("неизвестные столбцы TSV")
	}
	return rows[1:], nil
}

// Reference связывает официальный субтитр с оригиналом и ID дубля.
type Reference struct{ Original, Russian string }

type References map[string]Reference

var alternateTake = regexp.MustCompile(`^(.+/cinema-lines/[^/]+/[^/]+)-[0-9a-f]{8}$`)

func (refs References) Russian(id, original string) string {
	ref, ok := refs[id]
	if !ok {
		if take := alternateTake.FindStringSubmatch(id); take != nil {
			ref = refs[take[1]]
		}
	}
	if original != "" && ref.Original != "" && ref.Original != original {
		return ""
	}
	return ref.Russian
}

func ReadReferences(dir string, episodes []int) (References, error) {
	refs := References{}
	for _, ep := range episodes {
		episode := fmt.Sprintf("episode-%02d", ep)
		path := filepath.Join(dir, episode+".tsv")
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue // Этап подготовки текстов импортирует недостающие эпизоды.
		}
		if err != nil {
			return nil, err
		}
		rows, err := tableRows(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, r := range rows {
			if strings.TrimSpace(r[9]) == "" {
				continue
			}
			var id string
			switch r[0] {
			case "FMOD":
				id = r[1]
			case "Sequencer":
				shot, ok := strings.CutPrefix(r[1], fmt.Sprintf("LS_SDN_EP%02d_SQ", ep))
				if !ok || r[7] != "1" {
					continue
				}
				id = episode + "/cinema-lines/" + r[2] + "/" + strings.ToLower(shot)
			default:
				continue
			}
			sub := Reference{strings.TrimSpace(r[8]), strings.TrimSpace(r[9])}
			if old, ok := refs[id]; ok && old != sub {
				sub = Reference{}
			}
			refs[id] = sub
		}
	}
	return refs, nil
}

// Сохраняет ручные привязки и добавляет только отсутствующие строки.
// Повторный запуск оставляет готовую таблицу побайтно прежней.
func mergeTable(path string, rows []row) (int, error) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	cw.Comma = '\t'
	cw.UseCRLF = true
	type identity [5]string
	id := func(v []string) identity { return identity{v[0], v[1], v[2], v[4], v[5]} }
	seen := map[identity]bool{}
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if err == nil {
		records, e := tableRows(existing)
		if e != nil {
			return 0, fmt.Errorf("%s: %w", path, e)
		}
		for _, v := range records {
			seen[id(v)] = true
		}
		buf.Write(existing)
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			buf.WriteByte('\n')
		}
	} else if err = cw.Write(fieldNames); err != nil {
		return 0, err
	}
	count := 0
	for _, r := range rows {
		k := id(r[:])
		if seen[k] {
			continue
		}
		seen[k] = true
		if err = cw.Write(r[:]); err != nil {
			return 0, err
		}
		count++
	}
	if count == 0 && existing != nil {
		return 0, nil
	}
	cw.Flush()
	if err = cw.Error(); err != nil {
		return 0, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".subtitles-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(buf.Bytes())
	closeErr := tmp.Close()
	if err != nil {
		return 0, err
	}
	if closeErr != nil {
		return 0, closeErr
	}
	return count, os.Rename(tmp.Name(), path)
}

func Import(ctx context.Context, steam, dest string, episodes []int, samples map[int][]Sample) error {
	if len(episodes) == 0 {
		return fmt.Errorf("укажите номера эпизодов Dispatch в subtitles.episodes")
	}
	for _, ep := range episodes {
		if ep < 1 || ep > 8 {
			return fmt.Errorf("неизвестный эпизод Dispatch %d", ep)
		}
	}
	tmp, err := os.MkdirTemp("", "dispatch-subtitles-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	activity.Step(ctx, activity.Subtitles, 0, len(episodes), "Архивы игры")
	if err = unpack(ctx, steam, tmp, episodes); err != nil {
		return err
	}
	dirs, err := filepath.Glob(filepath.Join(tmp, "Dispatch", "Content", "Localization", "*"))
	if err != nil {
		return err
	}
	catalogs := map[string]catalog{}
	for _, dir := range dirs {
		rows, err := readCatalog(dir)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		catalogs[filepath.Base(dir)] = rows
	}
	for i, ep := range episodes {
		activity.Step(ctx, activity.Subtitles, i, len(episodes), fmt.Sprintf("Эпизод %d", ep))
		rows, err := episodeRows(ctx, tmp, ep, catalogs, samples[ep])
		if err != nil {
			return err
		}
		name := filepath.Join(dest, fmt.Sprintf("episode-%02d.tsv", ep))
		added, err := mergeTable(name, rows)
		if err != nil {
			return err
		}
		incomplete := 0
		for _, r := range rows {
			if r[8] == "" || r[9] == "" {
				incomplete++
			}
		}
		activity.Printf(ctx, "Эпизод %d · строк из игры %d · без полного текста %d · добавлено %d · %s\n", ep, len(rows), incomplete, added, name)
		activity.Step(ctx, activity.Subtitles, i+1, len(episodes), "")
	}
	return nil
}

// SaveReferences сохраняет проверенные связи исходной записи с официальным текстом.
func SaveReferences(dir string, ep int, refs References) error {
	var rows []row
	for _, id := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[id]
		rows = append(rows, row{"FMOD", id, "", "", "", "", "", "1", ref.Original, ref.Russian})
	}
	_, err := mergeTable(filepath.Join(dir, fmt.Sprintf("episode-%02d.tsv", ep)), rows)
	return err
}
