package dub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

const loraStage = "LoRA персонажей"
const minClips = 24
const maxClips = 96
const minSeconds = 60

type voiceClip struct {
	ID, Text, Hash string
	Seconds        float64
	Timeline       bool
}
type voiceCorpus struct {
	clips     []voiceClip
	key       string
	legacyKey string
	seconds   float64
}
type adapterState struct {
	Input      string
	Clips      int
	Seconds    float64
	AdapterSHA string
	Check      *cosyCheck `json:"check,omitempty"`
}

func (p *profile) needsAdapters(stage string) bool {
	return p.engine != sileroTTS && (stage == "lora" || stage == "build" && p.engine.curatedLoRA() || (stage == "render" || stage == "build") && p.Progress.Pending > 0)
}

func (p *profile) verifiedClip(c voiceClip) bool {
	t := p.Progress.Transcripts[c.ID]
	return c.Text != "" && t.Audio == c.Hash && t.Language == p.SourceLanguage && t.Text == signature(c.Text)
}

type trainingRow struct {
	Audio      string  `json:"audio"`
	Text       string  `json:"text"`
	Seconds    float64 `json:"seconds"`
	Validation bool    `json:"validation,omitempty"`
}

func enoughClips(count int, seconds float64) bool { return count >= minClips && seconds >= minSeconds }

// Исходники игр обычно PCM. Длительность читаем из заголовка без декодирования всей дорожки.
func clipDuration(ctx context.Context, path string) (float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var header [12]byte
	if _, err = io.ReadFull(f, header[:]); err == nil && string(header[:4]) == "RIFF" && string(header[8:]) == "WAVE" {
		var rate uint32
		var chunk [8]byte
		for {
			if _, err = io.ReadFull(f, chunk[:]); err != nil {
				break
			}
			size := int64(le.Uint32(chunk[4:]))
			switch string(chunk[:4]) {
			case "fmt ":
				var spec [16]byte
				if size < 16 {
					break
				}
				if _, err = io.ReadFull(f, spec[:]); err != nil {
					return 0, err
				}
				if tag := le.Uint16(spec[:]); tag == 1 || tag == 3 || tag == 0xfffe {
					rate = le.Uint32(spec[8:])
				}
				size -= 16
			case "data":
				if rate > 0 {
					return float64(size) / float64(rate), nil
				}
			}
			if _, err = f.Seek(size+size%2, io.SeekCurrent); err != nil {
				break
			}
		}
	}
	w, err := probe(ctx, path)
	if err != nil {
		return 0, err
	}
	return w.seconds(), nil
}

func transcriptWords(s string) []string { return contextWords.FindAllString(strings.ToLower(s), -1) }

func matchingTranscript(a, b []string) bool {
	row := make([]int, len(b)+1)
	for i := range row {
		row[i] = i
	}
	for i, word := range a {
		prev := row[0]
		row[0] = i + 1
		for j, other := range b {
			cost := 0
			if word != other {
				cost = 1
			}
			old := row[j+1]
			row[j+1] = min(old+1, row[j]+1, prev+cost)
			prev = old
		}
	}
	return len(a) > 0 && 5*row[len(b)] <= max(len(a), len(b))
}

func (p *profile) corpusClip(ctx context.Context, l lineSpec, cinematic bool) (voiceClip, error) {
	path := p.file(p.Paths.Original, l.ID+".wav")
	hash := p.originalHashes[l.ID]
	if hash == "" {
		var err error
		hash, err = fileDigest(path)
		if os.IsNotExist(err) {
			return voiceClip{}, nil
		}
		if err != nil {
			return voiceClip{}, err
		}
	}
	seconds, err := clipDuration(ctx, path)
	if err != nil {
		return voiceClip{}, fmt.Errorf("%s: %w", l.ID, err)
	}
	minDuration, maxDuration, minWords := 1.5, 9.0, 3
	if p.engine.curatedLoRA() {
		minDuration, maxDuration, minWords = .73, 19, 2
	}
	if seconds < minDuration || seconds > maxDuration {
		return voiceClip{}, nil
	}
	txt, err := p.sourceText(l.ID)
	if err != nil {
		return voiceClip{}, err
	}
	count := len(transcriptWords(txt))
	if p.engine.curatedLoRA() {
		count = len(strings.Fields(normalizedSpeech(txt)))
	}
	if txt != "" && count < minWords {
		return voiceClip{}, nil
	}
	return voiceClip{l.ID, txt, hash, seconds, cinematic}, nil
}

type corpusMode int

const (
	prepareMissing corpusMode = iota
	inspectForMenu
	improveReady
)

func (p *profile) indexCorpora(ctx context.Context, names ...string) error {
	return p.collectCorpora(ctx, prepareMissing, names...)
}

func (p *profile) collectCorpora(ctx context.Context, mode corpusMode, names ...string) error {
	if next := engineFrom(ctx); p.engine != next {
		p.closeCosy()
		p.cosyTrainer = nil
		p.engine = next
	}
	p.cosySources = nil
	if p.engine == sileroTTS {
		p.corpora, p.adapters = nil, nil
		return ctx.Err()
	}
	p.corpora = map[string]voiceCorpus{}
	p.adapters = map[string]adapterState{}
	missing := map[string]bool{}
	checkSources := map[string]bool{}
	for name := range p.Characters {
		if len(names) > 0 && !slices.Contains(names, name) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := p.cachedAdapter(name, "")
		if err != nil {
			return err
		}
		if state.AdapterSHA != "" {
			p.adapters[name] = state
			if p.engine.curatedLoRA() && state.Clips < maxCosyClips && (mode == improveReady || mode == inspectForMenu && state.Check != nil) {
				checkSources[name] = true
			}
			if mode == improveReady && state.Clips < maxCosyClips {
				missing[name] = true
			}
		} else if mode != improveReady {
			if state.Check != nil {
				p.adapters[name] = state
			}
			missing[name] = true
			if p.engine.curatedLoRA() {
				checkSources[name] = true
			}
		}
	}
	if len(missing) == 0 && len(checkSources) == 0 {
		return ctx.Err()
	}
	overlap := map[string]bool{}
	cinematic := map[string]bool{}
	for _, f := range p.Package.Files {
		for _, t := range f.Timelines {
			if p.engine.curatedLoRA() {
				markOverlaps(t.Clips, overlap)
			}
			for _, c := range t.Clips {
				cinematic[c.Line] = true
			}
		}
	}
	if len(checkSources) > 0 {
		keys, err := p.cosySourceKeys(ctx, checkSources, cinematic, overlap)
		if err != nil {
			return err
		}
		p.cosySources = keys
		for name := range checkSources {
			if p.cosyChecked(name) {
				delete(missing, name)
			} else if p.adapters[name].AdapterSHA == "" {
				delete(p.adapters, name)
			}
		}
		if len(missing) == 0 {
			return ctx.Err()
		}
	}
	grouped := map[string][]voiceClip{}
	report := activity.CheckReporter(ctx)
	for i, l := range p.Lines {
		if report != nil {
			report("", float64(i)/float64(len(p.Lines)+len(p.Characters)))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !missing[l.Character] || overlap[l.ID] {
			continue
		}
		if l.ID+".wav" == p.Characters[l.Character].Reference {
			continue
		}
		clip, err := p.corpusClip(ctx, l, cinematic[l.ID])
		if err != nil {
			return err
		}
		if clip.ID != "" {
			grouped[l.Character] = append(grouped[l.Character], clip)
		}
	}
	var refs map[string]string
	if p.engine.curatedLoRA() {
		refs = p.qualityReferences()
	}
	checked := len(p.Lines)
	for name := range p.Characters {
		if report != nil {
			report("", float64(checked)/float64(len(p.Lines)+len(p.Characters)))
		}
		checked++
		if !missing[name] {
			continue
		}
		all := grouped[name]
		sort.Slice(all, func(i, j int) bool {
			if all[i].Timeline != all[j].Timeline {
				return !all[i].Timeline
			}
			return all[i].ID < all[j].ID
		})
		refHash := p.voices[name].referenceHash
		if refHash == "" && p.engine.curatedLoRA() && p.Characters[name].Reference != "" {
			refHash = p.originalHashes[strings.TrimSuffix(p.Characters[name].Reference, ".wav")]
			if refHash == "" {
				var err error
				refHash, err = fileDigest(p.file(p.Paths.Original, p.Characters[name].Reference))
				if err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		seenAudio := map[string]bool{refHash: true}
		seenText := map[string]bool{}
		c := voiceCorpus{}
		for _, clip := range all {
			key := strings.Join(transcriptWords(clip.Text), " ")
			if seenAudio[clip.Hash] || !p.engine.curatedLoRA() && key != "" && seenText[key] {
				continue
			}
			seenAudio[clip.Hash], seenText[key] = true, true
			c.clips = append(c.clips, clip)
			c.seconds += clip.Seconds
		}
		recipe := "qwen3-0.6b-r8-a16-v1"
		if p.engine.curatedLoRA() {
			recipe = signature(p.engine.corpusRecipe(), refHash, refs)
		}
		c.key = signature(recipe, p.SourceLanguage, c.clips)
		if p.engine.curatedLoRA() {
			c.legacyKey = c.key
			refText, err := p.sourceText(strings.TrimSuffix(p.Characters[name].Reference, ".wav"))
			if err != nil {
				return err
			}
			if refText != "" {
				c.key = signature(c.key, refText)
			}
		}
		p.corpora[name] = c
		if mode == improveReady {
			continue
		}
		state, err := p.cachedAdapter(name, c.key)
		if err != nil {
			return err
		}
		if state.Input != "" {
			p.adapters[name] = state
		}
	}
	return nil
}

func (p *profile) adapterDir(name string) string {
	dir := p.file(p.Paths.Characters, name)
	if p.engine == spero {
		return filepath.Join(dir, "spero-1")
	}
	if p.engine == fishS2 {
		return filepath.Join(dir, "fish-s2-pro")
	}
	if p.engine == voxCPM {
		return filepath.Join(dir, "voxcpm2")
	}
	if p.engine == cosyVoice {
		return filepath.Join(dir, "cosyvoice3")
	}
	return dir
}
func (p *profile) adapterFile(name, key string) string {
	ext := ".gguf"
	if p.engine.curatedLoRA() {
		ext = ".safetensors"
	}
	return filepath.Join(p.adapterDir(name), key+ext)
}
func (p *profile) cachedAdapter(name, key string) (adapterState, error) {
	dir := p.adapterDir(name)
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	legacy := p.engine == qwenTTS && os.IsNotExist(err)
	if legacy {
		data, err = os.ReadFile(p.file(legacyLoRA, filepath.Join(name, "state.json")))
	}
	if err != nil && !os.IsNotExist(err) {
		return adapterState{}, err
	}
	var s adapterState
	if json.Unmarshal(data, &s) != nil || !hexID(s.Input, 64) || key != "" && s.Input != key {
		return adapterState{}, nil
	}
	if s.AdapterSHA == "" {
		// У проверенного Spero-корпуса записей может быть достаточно, даже если
		// персональная LoRA уступила штатному голосу на контрольных записях.
		if p.engine == spero && s.Check != nil && s.Check.Input == s.Input && s.Check.Weights == "" && s.Check.Sources != "" {
			return s, nil
		}
		if key == "" || enoughClips(s.Clips, s.Seconds) {
			return adapterState{}, nil
		}
		return s, nil
	}
	if len(s.AdapterSHA) != 64 || !enoughClips(s.Clips, s.Seconds) {
		return adapterState{}, nil
	}
	h, err := fileDigest(p.adapterFile(name, s.Input))
	if legacy && os.IsNotExist(err) {
		h, err = fileDigest(p.file(legacyLoRA, filepath.Join(name, s.Input+".gguf")))
	}
	if err != nil && !os.IsNotExist(err) {
		return adapterState{}, err
	}
	if h != s.AdapterSHA {
		return adapterState{}, nil
	}
	return s, nil
}

func (p *profile) trainingRows(ctx context.Context, c voiceCorpus, tmp string) ([]trainingRow, error) {
	var rows []trainingRow
	var asr transcriber
	seen := map[string]bool{}
	for i, clip := range c.clips {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Отбор заканчивается при исчерпании кандидатов или заполнении выборки.
		percent := max(100*i/len(c.clips), 100*len(rows)/maxClips)
		activity.Send(ctx, activity.Event{Message: fmt.Sprintf("Отбор · проверено %d/%d · принято %d · %s", i, len(c.clips), len(rows), clip.ID), Done: percent, Total: 100})
		src := p.file(p.Paths.Original, clip.ID+".wav")
		txt := clip.Text
		if !p.verifiedClip(clip) {
			heard, err := asr.recognize(ctx, src, p.SourceLanguage)
			if errors.Is(err, errNoSpeech) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if txt != "" && !matchingTranscript(transcriptWords(txt), transcriptWords(heard)) {
				continue
			}
			if txt == "" {
				txt = heard
			}
		}
		words := transcriptWords(txt)
		key := strings.Join(words, " ")
		if len(words) < 3 || seen[key] {
			continue
		}
		audio := filepath.Join(tmp, fmt.Sprintf("clip-%03d.wav", len(rows)))
		if err := runAudioTool(ctx, "ffmpeg", "-nostdin", "-v", "error", "-i", src, "-map", "0:a:0", "-ar", "24000", "-ac", "1", "-c:a", "pcm_s16le", audio); err != nil {
			return nil, err
		}
		rows = append(rows, trainingRow{Audio: audio, Text: txt, Seconds: clip.Seconds})
		seen[key] = true
		if len(rows) == maxClips {
			break
		}
	}
	return rows, nil
}

func (p *profile) trainAdapter(ctx context.Context, name string, rows []trainingRow, tmp, previous string) (string, error) {
	data, err := json.Marshal(rows)
	if err != nil {
		return "", err
	}
	manifest := filepath.Join(tmp, "corpus.json")
	if err = os.WriteFile(manifest, data, 0600); err != nil {
		return "", err
	}
	if models.TrainingGPU(ctx) {
		ctx = models.WithDevice(ctx, models.GPU)
	}
	if p.engine == fishS2 {
		if err := checkFishStartupRAM(ctx); err != nil {
			return "", err
		}
	}
	var run func(context.Context, string, string, uint64) error
	output := filepath.Join(tmp, "adapter.gguf")
	if p.engine.curatedLoRA() {
		if p.cosyTrainer == nil {
			p.cosyTrainer, err = p.engine.prepare(ctx)
		}
		if err != nil {
			return "", err
		}
		voice := ""
		if p.engine == spero {
			voice, err = p.speroVoice(ctx, p.file(p.Paths.Original, p.Characters[name].Reference))
			if err != nil {
				return "", err
			}
		}
		run = func(ctx context.Context, manifest, output string, budget uint64) error {
			return p.cosyTrainer.TrainCompared(ctx, manifest, output, budget, previous, voice)
		}
		output = filepath.Join(tmp, "adapter.safetensors")
	} else {
		if p.trainer == nil {
			p.trainer, err = models.PrepareQwenTrainer(ctx)
		}
		if err != nil {
			return "", err
		}
		run = p.trainer.Train
	}
	err = withVRAM(ctx, func(ctx context.Context) error {
		budget, err := gpuBudget(ctx, 4096*mib, "Обучение LoRA")
		if err != nil {
			return err
		}
		return run(ctx, manifest, output, budget)
	})
	return output, err
}

func (p *profile) prepareAdapter(ctx context.Context, name string, c voiceCorpus) (adapterState, error) {
	s := adapterState{Input: c.key, Clips: len(c.clips), Seconds: c.seconds}
	dir, err := filepath.Abs(p.adapterDir(name))
	if err != nil {
		return s, err
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return s, err
	}
	if enoughClips(s.Clips, s.Seconds) {
		tmp, err := os.MkdirTemp(dir, ".training-")
		if err != nil {
			return s, err
		}
		defer os.RemoveAll(tmp)
		if p.engine.curatedLoRA() {
			return p.fitCosy(ctx, name, c, tmp, adapterState{})
		}
		rows, err := p.trainingRows(ctx, c, tmp)
		if err != nil {
			return s, err
		}
		s.Clips, s.Seconds = len(rows), 0
		for _, r := range rows {
			s.Seconds += r.Seconds
		}
		if enoughClips(s.Clips, s.Seconds) {
			activity.Action(ctx, fmt.Sprintf("Обучение LoRA · %s · %s", p.engine, name))
			path, err := p.trainAdapter(ctx, name, rows, tmp, "")
			if err != nil {
				return s, err
			}
			s.AdapterSHA, err = fileDigest(path)
			if err != nil {
				return s, err
			}
			if err = ctx.Err(); err != nil {
				return s, err
			}
			if err = os.Rename(path, p.adapterFile(name, c.key)); err != nil {
				return s, err
			}
		}
	} else if p.engine.curatedLoRA() {
		p.cosySelection(name).Report(ctx, 0, name+" · Недостаточно исходных записей для отбора")
	}
	if err = ctx.Err(); err != nil {
		return s, err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return s, err
	}
	return s, atomicWrite(filepath.Join(dir, "state.json"), raw)
}

func (p *profile) prepareTakeAdapters(ctx context.Context, names ...string) error {
	if err := p.indexCorpora(ctx, names...); err != nil {
		return err
	}
	return p.prepareAdapters(ctx)
}

func (p *profile) prepareAdapters(ctx context.Context) error {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(p.corpora)) {
		if _, ready := p.adapters[name]; !ready {
			names = append(names, name)
		}
	}
	trained := 0
	for _, s := range p.adapters {
		if s.AdapterSHA != "" {
			trained++
		}
	}
	activity.Printf(ctx, "%s · используются готовые LoRA: %d · по образцу: %d · осталось подготовить: %d\n", p.engine, trained, len(p.adapters)-trained, len(names))
	if len(names) == 0 {
		return ctx.Err()
	}
	for i, name := range names {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, loraStage, i, len(names), name)
		s, err := p.prepareAdapter(ctx, name, p.corpora[name])
		if err != nil {
			return fmt.Errorf("LoRA %s: %w", name, err)
		}
		p.adapters[name] = s
		mode := "озвучка по образцу"
		if s.AdapterSHA != "" {
			mode = "LoRA готова"
		}
		activity.Printf(ctx, "%s · %s · %s · записей %d, %.1f с\n", name, p.engine, mode, s.Clips, s.Seconds)
		activity.Step(ctx, loraStage, i+1, len(names), "")
	}
	return nil
}
