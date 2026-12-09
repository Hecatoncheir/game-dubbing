package dub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

const maxCosyClips = 120
const cosyCorpusRecipe = "cosyvoice3-2512-curated-r8-a16-v1"

func (e ttsEngine) corpusRecipe() string {
	if e == omniVoice {
		return "omnivoice-3fc979d1-attn-r8-a16-v1"
	}
	if e == spero {
		return "spero1-qwen17-stock-r8-a16-v1"
	}
	if e == fishS2 {
		return "fish-s2-pro-fast-ar-r8-a16-v1"
	}
	if e == voxCPM {
		return "voxcpm2-2.0.3-curated-r8-a16-v1"
	}
	return cosyCorpusRecipe
}

const improveStage = "lora-upgrade"

type corpusRow struct {
	ID         string  `json:"id"`
	SHA        string  `json:"sha256"`
	Text       string  `json:"text"`
	Seconds    float64 `json:"seconds"`
	Validation bool    `json:"validation,omitempty"`
}
type corpusScores struct {
	Baseline   *float64 `json:"baseline"`
	Best       float64  `json:"best"`
	Validation int      `json:"validation"`
}
type cosyCorpusReport struct {
	Recipe string       `json:"recipe"`
	Rows   []corpusRow  `json:"rows"`
	Scores corpusScores `json:"scores"`
}
type corpusCheck struct {
	Input, Active string
	Accepted      int
	Reason        string
}

func markOverlaps(clips []timelineClip, over map[string]bool) {
	sorted := slices.Clone(clips)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Start < sorted[j].Start })
	for i, a := range sorted {
		for _, b := range sorted[i+1:] {
			if b.Start >= a.End {
				break
			}
			if a.Line != b.Line && b.End > a.Start {
				over[a.Line], over[b.Line] = true, true
			}
		}
	}
}

func (p *profile) qualityReferences() map[string]string {
	refs := map[string]string{}
	for name, c := range p.Characters {
		refs[name] = signature(c.Reference, p.voices[name].referenceHash)
	}
	return refs
}

func (p *profile) cosyClipOrder(ctx context.Context, name string, c voiceCorpus, tmp, cache string) ([]string, error) {
	file := filepath.Join(cache, "ranking.json")
	var result struct {
		Key string
		IDs []string
	}
	if err := readJSON(file, &result); err == nil && result.Key == c.key {
		return result.IDs, nil
	}
	if err := p.checkVoiceReference(name); err != nil {
		return nil, err
	}
	trainCtx := ctx
	if models.TrainingGPU(ctx) {
		trainCtx = models.WithDevice(ctx, models.GPU)
	}
	var err error
	if p.cosyTrainer == nil {
		p.cosyTrainer, err = p.engine.prepare(trainCtx)
		if err != nil {
			return nil, err
		}
	}
	type item struct {
		ID     string `json:"id"`
		Audio  string `json:"audio"`
		Cinema bool   `json:"cinema"`
	}
	cfg := struct {
		Reference string            `json:"reference"`
		Rivals    []string          `json:"rivals"`
		Clips     []item            `json:"clips"`
		Hashes    map[string]string `json:"hashes"`
	}{Reference: p.file(p.Paths.Original, p.Characters[name].Reference), Hashes: map[string]string{}}
	cfg.Hashes[cfg.Reference] = p.voices[name].referenceHash
	for _, other := range slices.Sorted(maps.Keys(p.Characters)) {
		if other == name {
			continue
		}
		path := p.file(p.Paths.Original, p.Characters[other].Reference)
		if st, e := os.Stat(path); e == nil && st.Mode().IsRegular() && path != cfg.Reference {
			cfg.Rivals = append(cfg.Rivals, path)
			cfg.Hashes[path] = p.voices[other].referenceHash
		}
	}
	for _, r := range c.clips {
		path := p.file(p.Paths.Original, r.ID+".wav")
		cfg.Clips = append(cfg.Clips, item{r.ID, path, r.Timeline})
		cfg.Hashes[path] = r.Hash
	}
	input, output := filepath.Join(tmp, "sources.json"), filepath.Join(tmp, "ranked.json")
	if err := saveJSON(input, cfg); err != nil {
		return nil, err
	}
	activity.Action(ctx, "Проверка говорящего и чистоты исходных записей")
	if err := p.cosyTrainer.RankClips(ctx, input, output, p.file(".game-dubbing", "audio-analysis")); err != nil {
		return nil, err
	}
	if err := readJSON(output, &result.IDs); err != nil {
		return nil, err
	}
	result.Key = c.key
	return result.IDs, saveJSON(file, result)
}

// При ограничении размера даём каждому каталогу шанс попасть в выборку.
func spreadClips(ids []string) []string {
	groups := map[string][]string{}
	var order []string
	for _, id := range ids {
		g, _, ok := strings.Cut(id, "/")
		if !ok {
			g = ""
		}
		if len(groups[g]) == 0 {
			order = append(order, g)
		}
		groups[g] = append(groups[g], id)
	}
	out := make([]string, 0, len(ids))
	for len(out) < len(ids) {
		for _, g := range order {
			q := groups[g]
			if len(q) > 0 {
				out = append(out, q[0])
				groups[g] = q[1:]
			}
		}
	}
	return out
}

func normalizedSpeech(s string) string {
	s = strings.NewReplacer("’", "'", "‘", "'").Replace(strings.ToLower(s))
	s = strings.NewReplacer("won't", "will not", "can't", "can not", "n't", " not", "'ll", " will", "'ve", " have", "'re", " are", "'m", " am").Replace(s)
	var result []string
	for _, token := range transcriptWords(s) {
		// В языках без пробелов одна непрерывная строка может содержать целую фразу.
		var segment strings.Builder
		for _, r := range token {
			if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar) {
				if segment.Len() > 0 {
					result = append(result, segment.String())
					segment.Reset()
				}
				result = append(result, string(r))
			} else {
				segment.WriteRune(r)
			}
		}
		if segment.Len() > 0 {
			result = append(result, segment.String())
		}
	}
	return strings.Join(result, " ")
}

func verifiedSpeech(ctx context.Context, a *transcriber, path, text, lang, tmp string) (string, error) {
	first, err := a.recognize(ctx, path, lang)
	if err != nil && !errors.Is(err, errNoSpeech) {
		return "", err
	}
	if text != "" && normalizedSpeech(first) == normalizedSpeech(text) {
		return text, nil
	}
	padded := filepath.Join(tmp, "asr-padded.wav")
	if err := runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-y", "-i", path, "-map", "0:a:0", "-af", "adelay=400:all=1,apad=pad_dur=0.45", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", padded); err != nil {
		return "", err
	}
	second, err := a.recognize(ctx, padded, lang)
	if errors.Is(err, errNoSpeech) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if text == "" {
		text = first
	}
	if normalizedSpeech(text) == normalizedSpeech(second) {
		return text, nil
	}
	return "", nil
}

func repeatedSpeech(text string, seen map[string]bool) bool {
	if seen[text] {
		return true
	}
	words := strings.Fields(text)
	if len(words) < 12 {
		return false
	}
	for prev := range seen {
		other := strings.Fields(prev)
		if min(len(words), len(other)) < 12 || max(len(words), len(other))-min(len(words), len(other)) > 1 {
			continue
		}
		i, j := 0, 0
		changes := 0
		for i < len(words) && j < len(other) {
			if words[i] == other[j] {
				i++
				j++
				continue
			}
			changes++
			if changes > 1 {
				break
			}
			if len(words) >= len(other) {
				i++
			}
			if len(other) >= len(words) {
				j++
			}
		}
		if changes+len(words)-i+len(other)-j <= 1 {
			return true
		}
	}
	return false
}

func assignValidation(rows []corpusRow, previous []corpusRow) bool {
	pinned := map[string]bool{}
	for _, r := range previous {
		if r.Validation {
			pinned[signature(r.SHA, r.Text)] = true
		}
	}
	ordered := make([]int, 0, len(rows))
	for i, r := range rows {
		key := signature(r.SHA, r.Text)
		if pinned[key] {
			rows[i].Validation = true
			delete(pinned, key)
		} else {
			ordered = append(ordered, i)
		}
	}
	if len(pinned) > 0 || len(ordered) < 2 {
		return false
	}
	sort.Slice(ordered, func(i, j int) bool { return rows[ordered[i]].SHA < rows[ordered[j]].SHA })
	want := min(30, max(2, len(rows)/10)) - (len(rows) - len(ordered))
	for _, i := range ordered[:max(0, want)] {
		rows[i].Validation = true
	}
	return true
}

// Прежние контрольные реплики проверяем первыми и только один раз.
func cosyCandidateOrder(ids []string, byID map[string]voiceClip, previous []corpusRow) []string {
	eligible := map[string]bool{}
	for _, id := range ids {
		if _, ok := byID[id]; ok {
			eligible[id] = true
		}
	}
	ordered := make([]string, 0, len(eligible))
	for _, r := range previous {
		if r.Validation && eligible[r.ID] && byID[r.ID].Hash == r.SHA {
			ordered = append(ordered, r.ID)
			delete(eligible, r.ID)
		}
	}
	for _, id := range spreadClips(ids) {
		if eligible[id] {
			ordered = append(ordered, id)
			delete(eligible, id)
		}
	}
	return ordered
}

func (p *profile) cosySelection(name string) activity.LoRASelection {
	return activity.LoRASelection{Found: p.cosySources[name].found, Candidates: -1, Limit: maxCosyClips}
}

func (p *profile) selectCosyRows(ctx context.Context, name string, c voiceCorpus, previous []corpusRow, tmp, cache string) ([]corpusRow, error) {
	progress := p.cosySelection(name)
	progress.Report(ctx, 0, name+" · Предварительный отбор")
	ids, err := p.cosyClipOrder(ctx, name, c, tmp, cache)
	if err != nil {
		return nil, err
	}
	byID := map[string]voiceClip{}
	for _, r := range c.clips {
		byID[r.ID] = r
	}
	ids = cosyCandidateOrder(ids, byID, previous)
	progress.Candidates = len(ids)
	var asr transcriber
	var rows []corpusRow
	seen := map[string]bool{}
	refText, err := p.sourceText(strings.TrimSuffix(p.Characters[name].Reference, ".wav"))
	if err != nil {
		return nil, err
	}
	if refText != "" {
		seen[normalizedSpeech(refText)] = true
	}
	usedAudio := map[string]bool{}
	checked := 0
	for j, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		progress.Report(ctx, j, fmt.Sprintf("Сверка текста · кандидат %d/%d · %s", j+1, len(ids), id))
		checked = j + 1
		r := byID[id]
		if usedAudio[r.Hash] {
			continue
		}
		usedAudio[r.Hash] = true
		if seen[normalizedSpeech(r.Text)] && r.Text != "" {
			continue
		}
		text := r.Text
		if !p.verifiedClip(r) {
			memo := filepath.Join(cache, "texts", signature(cosyCorpusRecipe, r.Hash, p.SourceLanguage, text)+".json")
			if err := readJSON(memo, &text); err != nil {
				if !os.IsNotExist(err) {
					return nil, err
				}
				text, err = verifiedSpeech(ctx, &asr, p.file(p.Paths.Original, id+".wav"), r.Text, p.SourceLanguage, tmp)
				if err != nil {
					return nil, err
				}
				if err = saveJSON(memo, text); err != nil {
					return nil, err
				}
			}
		}
		key := normalizedSpeech(text)
		if len(strings.Fields(key)) < 2 || repeatedSpeech(key, seen) || strings.ContainsAny(text, "[]<>()") {
			continue
		}
		rows = append(rows, corpusRow{ID: id, SHA: r.Hash, Text: text, Seconds: r.Seconds})
		progress.Accepted = len(rows)
		seen[key] = true
		if len(rows) == maxCosyClips {
			break
		}
	}
	progress.Report(ctx, checked, fmt.Sprintf("%s · Отбор завершён · проверено %d/%d", name, checked, len(ids)))
	return rows, nil
}

func (p *profile) fitCosy(ctx context.Context, name string, c voiceCorpus, tmp string, active adapterState) (adapterState, error) {
	dir := p.adapterDir(name)
	cache := p.file(".game-dubbing", filepath.Join("cosy-corpora", name))
	var prev cosyCorpusReport
	oldFile := ""
	if active.AdapterSHA != "" {
		oldFile = p.adapterFile(name, active.Input)
		if err := readJSON(filepath.Join(dir, active.Input+".corpus.json"), &prev); err != nil && !os.IsNotExist(err) {
			return active, err
		}
	}
	rows, err := p.selectCosyRows(ctx, name, c, prev.Rows, tmp, cache)
	if err != nil {
		return active, err
	}
	s := adapterState{Input: c.key, Clips: len(rows)}
	for _, r := range rows {
		s.Seconds += r.Seconds
	}
	keep := func(reason string) (adapterState, error) {
		activity.Printf(ctx, "%s · %s · прошли отбор %d\n", name, reason, len(rows))
		if active.AdapterSHA == "" {
			if p.engine == spero || p.engine == omniVoice {
				return p.saveCosyCheck(ctx, name, s, c.key, reason)
			}
			return s, saveJSON(filepath.Join(dir, "state.json"), s)
		}
		return p.saveCosyCheck(ctx, name, active, c.key, reason)
	}
	if !enoughClips(s.Clips, s.Seconds) {
		return keep("недостаточно чистых записей")
	}
	if !assignValidation(rows, prev.Rows) {
		return keep("не удалось восстановить контрольные реплики прежнего обучения")
	}
	manifest := make([]trainingRow, 0, len(rows))
	for i, r := range rows {
		audio := filepath.Join(tmp, fmt.Sprintf("clip-%03d.wav", i))
		if err := runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", p.file(p.Paths.Original, r.ID+".wav"), "-map", "0:a:0", "-ar", "24000", "-ac", "1", "-c:a", "pcm_s16le", audio); err != nil {
			return active, err
		}
		manifest = append(manifest, trainingRow{Audio: audio, Text: r.Text, Seconds: r.Seconds, Validation: r.Validation, Language: p.SourceLanguage})
	}
	activity.Action(ctx, fmt.Sprintf("Обучение LoRA · %s · %s · %d реплик", p.engine, name, len(rows)))
	path, err := p.trainAdapter(ctx, name, manifest, tmp, oldFile)
	if err != nil {
		return active, err
	}
	report := cosyCorpusReport{Recipe: p.engine.corpusRecipe(), Rows: rows}
	if err = readJSON(path+".scores.json", &report.Scores); err != nil {
		return active, err
	}
	if active.AdapterSHA != "" || p.engine == spero || p.engine == omniVoice {
		baseline := "действующая LoRA"
		if active.AdapterSHA == "" {
			baseline = "озвучка по образцу"
			if p.engine == spero {
				baseline = "штатная LoRA Spero-1"
			}
		}
		if report.Scores.Baseline == nil {
			return active, fmt.Errorf("отсутствует контрольная оценка для сравнения (%s)", baseline)
		}
		activity.Printf(ctx, "Контрольные реплики · %s %.4f · новая LoRA %.4f\n", baseline, *report.Scores.Baseline, report.Scores.Best)
		if report.Scores.Best >= *report.Scores.Baseline {
			return keep("по результатам проверки сохранена " + baseline)
		}
	}
	if err = ctx.Err(); err != nil {
		return active, err
	}
	s.AdapterSHA, err = fileDigest(path)
	if err != nil {
		return active, err
	}
	if err = os.Rename(path, p.adapterFile(name, c.key)); err != nil {
		return active, err
	}
	if err = saveJSON(filepath.Join(dir, c.key+".corpus.json"), report); err != nil {
		return active, err
	}
	reason := "LoRA обучена на этих исходниках"
	if active.AdapterSHA != "" {
		reason = "установлена улучшенная LoRA"
	}
	return p.saveCosyCheck(ctx, name, s, c.key, reason)
}

func (p *profile) improveCosy(ctx context.Context, name string) error {
	var only []string
	if name != "" {
		if _, ok := p.Characters[name]; !ok {
			return fmt.Errorf("неизвестный персонаж %q", name)
		}
		only = []string{name}
	}
	if err := p.collectCorpora(ctx, improveReady, only...); err != nil {
		return err
	}
	defer p.closeCosy()
	names := slices.Sorted(maps.Keys(p.corpora))
	if skipped := len(p.adapters) - len(names); skipped > 0 {
		activity.Printf(ctx, "Готовые LoRA · повторная проверка не требуется: %d\n", skipped)
	}
	for i, n := range names {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, loraStage, i, len(names), n)
		c, s := p.corpora[n], p.adapters[n]
		reason, err := p.previousCosyResult(n, c, s)
		if err != nil {
			return err
		}
		if reason == "" && !enoughClips(len(c.clips), c.seconds) {
			reason = "недостаточно исходных записей для улучшения"
			p.cosySelection(n).Report(ctx, 0, n+" · "+reason)
		}
		if reason != "" {
			next, err := p.saveCosyCheck(ctx, n, s, c.key, reason)
			if err != nil {
				return err
			}
			p.adapters[n] = next
			activity.Printf(ctx, "%s · %s\n", n, reason)
			continue
		}
		tmp, err := os.MkdirTemp(p.adapterDir(n), ".training-")
		if err != nil {
			return err
		}
		next, err := p.fitCosy(ctx, n, c, tmp, s)
		os.RemoveAll(tmp)
		if err != nil {
			return fmt.Errorf("LoRA %s: %w", n, err)
		}
		p.adapters[n] = next
		if next.AdapterSHA != s.AdapterSHA {
			activity.Printf(ctx, "%s · установлена новая LoRA · записей %d\n", n, next.Clips)
		}
	}
	activity.Step(ctx, loraStage, len(names), len(names), "")
	return nil
}
