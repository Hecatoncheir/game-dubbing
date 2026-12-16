package dub

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"game-dubbing/internal/dispatch"
	"game-dubbing/internal/models"
	"game-dubbing/internal/poe2"

	"go.yaml.in/yaml/v3"
)

type gamePaths struct {
	Characters, Original, Translate, Dist string
	OriginalText                          string `yaml:"original_text"`
	TranslateText                         string `yaml:"translate_text"`
	DubText                               string `yaml:"translate_text_for_dub"`
	LegacyDub                             string `yaml:"dub,omitempty"`
}

func (d gamePaths) dirs() []string {
	return []string{d.Characters, d.Original, d.OriginalText, d.TranslateText, d.DubText, dubInstructionsDir, d.Translate, d.Dist}
}

type character struct {
	Reference, Fingerprint string
	Speaker                int
	PiperVoice             string `yaml:"piper_voice,omitempty" json:",omitempty"`
}
type lineSpec struct {
	ID        string `yaml:"id"`
	Character string
	Exact     bool `yaml:"exact_text"`
}
type packedFile struct {
	Format, Target, Line string
	SourceHash           string `yaml:"source_sha256"`
	Quality              int    `yaml:"vorbis_quality"`
	Samples              map[string]string
	Timelines            map[string]timelineSpec `yaml:"timelines,omitempty" json:",omitempty"`
}
type packageSpec struct {
	Tree    string `yaml:"tree,omitempty" json:",omitempty"`
	Archive string
	Files   []packedFile
}
type lineState struct {
	PresetEngine       string       `yaml:"preset_engine,omitempty" json:",omitempty"`
	TimingReview       string       `yaml:"timing_review,omitempty" json:",omitempty"`
	Delivery           deliveryMode `yaml:"delivery,omitempty" json:",omitempty"`
	AccentText         string       `yaml:"accent_text_sha256,omitempty" json:",omitempty"`
	PendingAccentInput string       `yaml:"pending_accent_input,omitempty" json:",omitempty"`
	MaxSpeed           float64      `yaml:"max_speech_speed,omitempty"`
	Reviewed           bool         `yaml:"listened,omitempty"`
	UseOriginal        bool         `yaml:"use_original,omitempty" json:",omitempty"`
	State              string       `yaml:"state"`
	Translated         bool         `yaml:"translated"`
	Adapted            bool         `yaml:"adapted,omitempty"`
	AdaptSource        string       `yaml:"adaptation_input_sha256,omitempty"`
	Official           bool         `yaml:"has_official_subtitle,omitempty"`
	Input              string       `yaml:"input_sha256,omitempty"`
	Audio              string       `yaml:"wav_sha256,omitempty"`
	Words              string       `yaml:"spoken_text_sha256,omitempty"`
	PhoneticSpelling   bool         `yaml:"phonetic_spelling,omitempty"`
	TranslationSource  string       `yaml:"translation_source_sha256,omitempty"`
	GeneratedText      string       `yaml:"generated_translation_sha256,omitempty"`
	Problem            string       `yaml:"problem,omitempty"`
}

const progressFile = ".game-dubbing/progress.json"

type progress struct {
	FolderRuns                                  map[string]map[string]string `yaml:"-" json:",omitempty"`
	Details                                     string                       `yaml:"details_file,omitempty" json:"-"`
	Total, Translated, Adapted, Dubbed, Pending int
	TranslationPercent                          float64 `yaml:"translation_percent"`
	Percent                                     float64
	Archive                                     string                     `yaml:"archive_status"`
	ArchiveInput                                string                     `yaml:"archive_input_sha256,omitempty"`
	ArchiveHash                                 string                     `yaml:"archive_sha256,omitempty"`
	Lines                                       map[string]lineState       `yaml:"lines,omitempty"`
	Characters                                  map[string]string          `yaml:"characters,omitempty"`
	Transcripts                                 map[string]transcriptState `yaml:"transcripts,omitempty"`
}
type transcriptState struct {
	Audio    string `yaml:"wav_sha256"`
	Text     string `yaml:"text_sha256"`
	Language string `yaml:"language"`
}
type subtitleSpec struct {
	LineKeys map[string]string `yaml:"line_keys,omitempty"`
	Format   string
	Episodes []int
}

type spec struct {
	Subtitles      *subtitleSpec `yaml:"subtitles,omitempty"`
	Version        int
	Game, Scope    string
	SteamAppID     string            `yaml:"steam_appid,omitempty"`
	SteamDir       string            `yaml:"steam_dir"`
	SourceLanguage string            `yaml:"source_language"`
	Pronunciations map[string]string `yaml:"pronunciations,omitempty"`
	Paths          gamePaths
	Characters     map[string]character
	Lines          []lineSpec
	Package        packageSpec
	Progress       progress
}
type profile struct {
	spec
	focus             []lineSpec // Ограничивает обработку, полный профиль сохраняется в контрольной точке.
	root              string
	document          yaml.Node
	voices            map[string]characterFiles
	references        dispatch.References
	needsReading      bool
	originalHashes    map[string]string
	corpora           map[string]voiceCorpus
	cosySources       map[string]cosySourceSet
	adapters          map[string]adapterState
	trainer           *models.QwenTrainer
	engine            ttsEngine
	cosy, cosyTrainer *models.CosyRuntime
	cosyGuard         *vramGuard
	cosyCPUOnly       bool
	qwen              *models.QwenRuntime
	silero            *models.SileroRuntime
	highVoices        map[string]bool
}

func localPath(s string) bool {
	return s != "" && s != "." && path.Clean(s) == s && filepath.IsLocal(s) && !strings.ContainsAny(s, ":\\\x00")
}

var markedSpokenWord = regexp.MustCompile(wordPart + `%?`)
var spokenWord = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+(?:[-’'][\p{L}\p{M}\p{N}]+)*%?`)

func (p *profile) spokenText(text string) string {
	if len(p.Pronunciations) == 0 {
		return text
	}
	return markedSpokenWord.ReplaceAllStringFunc(text, func(word string) string {
		if pronunciation, ok := p.Pronunciations[word]; ok {
			return pronunciation
		}
		return word
	})
}

func (p *profile) validate(stage string) error {
	if p.Version != 1 || p.Game == "" {
		return fmt.Errorf("нужны version: 1 и название игры")
	}
	for word, pronunciation := range p.Pronunciations {
		if word == "" || spokenWord.FindString(word) != word || strings.TrimSpace(pronunciation) == "" {
			return fmt.Errorf("проверьте произношение %q в pronunciations", word)
		}
	}
	if sub := p.Subtitles; sub != nil {
		if sub.Format != "dispatch" || len(sub.Episodes) == 0 {
			return fmt.Errorf("укажите subtitles.format: dispatch и список episodes")
		}
		seen := map[int]bool{}
		for _, ep := range sub.Episodes {
			if ep < 1 || ep > 8 || seen[ep] {
				return fmt.Errorf("неверный или повторный эпизод Dispatch %d", ep)
			}
			seen[ep] = true
		}
	}
	if stage == "subtitles" {
		if p.Subtitles == nil {
			return fmt.Errorf("добавьте в spec.yaml раздел subtitles с форматом и эпизодами")
		}
		return nil
	}
	if len(p.Characters) == 0 && !p.treeOnly() && !(stage == "status" && len(p.Lines) == 0 && p.Subtitles != nil) {
		return fmt.Errorf("нужны персонажи в characters или lines")
	}
	dirs := p.Paths.dirs()
	for i, s := range dirs {
		if !localPath(s) {
			return fmt.Errorf("недопустимый каталог %q", s)
		}
		for j, t := range dirs {
			if i != j && (s == t || strings.HasPrefix(s, t+"/")) {
				return fmt.Errorf("пересекаются каталоги %s и %s", s, t)
			}
		}
	}
	voiceFiles := map[string]bool{}
	for name := range p.Characters {
		voiceFiles[path.Join(name, "state.json")] = true
		voiceFiles[path.Join(name, "voxcpm2")] = true
		voiceFiles[path.Join(name, "spero-1")] = true
		voiceFiles[path.Join(name, "fish-s2-pro")] = true
		voiceFiles[path.Join(name, omniVoice.id())] = true
		voiceFiles[path.Join(name, "cosyvoice3")] = true
	}
	for name, c := range p.Characters {
		if !localPath(name) || !localPath(c.Reference) || !localPath(c.Fingerprint) || voiceFiles[c.Fingerprint] || c.Speaker < 0 || c.Speaker > 4 {
			return fmt.Errorf("неверное описание голоса %s", name)
		}
		if c.PiperVoice != "" && !models.ValidPiperVoice(c.PiperVoice) {
			return fmt.Errorf("неизвестный голос Piper %q у персонажа %s", c.PiperVoice, name)
		}
		voiceFiles[c.Fingerprint] = true
	}
	for file := range voiceFiles {
		for dir := file; dir != "."; dir = path.Dir(dir) {
			_, inCharacter := p.Characters[path.Dir(dir)]
			if dir != file && voiceFiles[dir] || inCharacter && adapterFilename.MatchString(path.Base(dir)) {
				return fmt.Errorf("путь %s пересекается с файлами голоса в characters", file)
			}
		}
	}
	ids := map[string]bool{}
	for _, l := range p.Lines {
		if !localPath(l.ID) || ids[l.ID] {
			return fmt.Errorf("неверный или повторный ID %q", l.ID)
		}
		if _, ok := p.Characters[l.Character]; !ok {
			return fmt.Errorf("%s: неизвестный персонаж %q", l.ID, l.Character)
		}
		ids[l.ID] = true
	}
	if stage == "characters" || stage == "lora" || stage == "status" && len(p.Lines) == 0 && p.Package.Tree == "" {
		return nil
	}
	if p.Package.Tree != "" {
		if !localPath(p.Package.Archive) || path.Ext(p.Package.Archive) != ".zip" || !localPath(p.Package.Tree) || len(p.Package.Files) != 0 {
			return fmt.Errorf("для package.tree нужны имя архива .zip и относительный путь к директории с готовыми файлами. Выберите один способ упаковки: tree или files")
		}
		for _, reserved := range []string{p.Paths.Dist, ".game-dubbing", reviewDir, dubInstructionsDir} {
			if p.Package.Tree == reserved || strings.HasPrefix(reserved, p.Package.Tree+"/") || strings.HasPrefix(p.Package.Tree, reserved+"/") {
				return fmt.Errorf("каталог package.tree пересекается со служебным каталогом %s", reserved)
			}
		}
		return nil
	}
	if len(p.Lines) == 0 {
		return fmt.Errorf("добавьте реплики в lines")
	}
	if !localPath(p.Package.Archive) || path.Ext(p.Package.Archive) != ".zip" || len(p.Package.Files) == 0 {
		return fmt.Errorf("нужны имя архива .zip и его содержимое")
	}
	targets := map[string]bool{}
	used := map[string]bool{}
	for _, f := range p.Package.Files {
		if !localPath(f.Target) || targets[strings.ToLower(f.Target)] {
			return fmt.Errorf("неверное или повторное назначение %q", f.Target)
		}
		targets[strings.ToLower(f.Target)] = true
		switch f.Format {
		case "wav":
			if !ids[f.Line] || len(f.Samples)+len(f.Timelines) != 0 {
				return fmt.Errorf("%s: нужен ID одной реплики", f.Target)
			}
			used[f.Line] = true
		case poe2.Format:
			if len(p.Package.Files) != 1 || f.Target != poe2.IndexPath || len(f.Samples) == 0 || len(f.Timelines) > 0 || f.Line != "" || !hexID(f.SourceHash, 64) || f.Quality < 0 || f.Quality > 10 {
				return fmt.Errorf("неверное описание замены Bundles2")
			}
			for virtual, id := range f.Samples {
				if !poe2.ValidPath(virtual) || !ids[id] || used[id] {
					return fmt.Errorf("неверное соответствие Bundles2 %q → %q", virtual, id)
				}
				used[id] = true
			}
		case "fmod-fsb5-vorbis":
			if len(f.Samples)+len(f.Timelines) == 0 || len(f.SourceHash) != 64 || f.Quality < 0 || f.Quality > 10 || f.Line != "" {
				return fmt.Errorf("%s: проверьте samples, source_sha256 и vorbis_quality", f.Target)
			}
			for sample, id := range f.Samples {
				if sample == "" || !ids[id] {
					return fmt.Errorf("%s: неизвестная замена %q", f.Target, id)
				}
				used[id] = true
			}
			for sample, t := range f.Timelines {
				if sample == "" || f.Samples[sample] != "" || !localPath(t.Original) || !strings.HasSuffix(t.Original, ".wav") || len(t.Clips) == 0 {
					return fmt.Errorf("%s: неверное описание дорожки %q", f.Target, sample)
				}
				for _, clip := range t.Clips {
					if !ids[clip.Line] || clip.Start < 0 || clip.End <= clip.Start || clip.SourceStart != nil && *clip.SourceStart < 0 {
						return fmt.Errorf("%s/%s: неверный интервал реплики %q", f.Target, sample, clip.Line)
					}
					used[clip.Line] = true
				}
			}
		default:
			return fmt.Errorf("неизвестный формат упаковки %q", f.Format)
		}
	}
	for id := range ids {
		if !used[id] {
			return fmt.Errorf("%s не входит в итоговый архив", id)
		}
	}
	return nil
}

func (p *profile) treeOnly() bool {
	return p.Package.Tree != "" && len(p.Lines) == 0
}

func (p *profile) characterDefaults() {
	discover := p.Characters == nil
	if discover {
		p.Characters = map[string]character{}
	}
	for _, l := range p.Lines {
		c, ok := p.Characters[l.Character]
		if (ok || discover) && c.Reference == "" {
			c.Reference = l.ID + ".wav"
			p.Characters[l.Character] = c
		}
	}
	for name, c := range p.Characters {
		if c.Fingerprint == "" || c.Fingerprint == name+".json" {
			c.Fingerprint = path.Join(name, "fingerprint.json")
			p.Characters[name] = c
		}
	}
}

func newProfile(root string) *profile {
	p := &profile{root: root}
	p.SourceLanguage = "en"
	p.Paths = gamePaths{Characters: "characters", Original: "original", OriginalText: "original_text", DubText: "translate_text_for_dub", TranslateText: "translate_text", Translate: "translate", Dist: "dist"}
	return p
}

func readProfile(root, stage string) (*profile, error) {
	return readSteamProfile(root, stage, nil)
}

func readSteamProfile(root, stage string, proposed []steamLine) (*profile, error) {
	raw, err := os.ReadFile(filepath.Join(root, "spec.yaml"))
	if err != nil {
		return nil, err
	}
	p := newProfile(root)
	p.Paths.TranslateText = "" // При чтении различаем старые поля translate/dub и новые имена.
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err = dec.Decode(&p.spec); err != nil {
		return nil, err
	}
	switch {
	case p.Paths.LegacyDub != "" && p.Paths.TranslateText != "":
		return nil, fmt.Errorf("укажите translate_text и translate без устаревшего ключа dub")
	case p.Paths.LegacyDub != "":
		p.Paths.TranslateText, p.Paths.Translate = p.Paths.Translate, p.Paths.LegacyDub
	case p.Paths.TranslateText == "":
		p.Paths.TranslateText = "translate_text"
	}
	if err = dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("ожидается один документ YAML")
	}
	if err = yaml.Unmarshal(raw, &p.document); err != nil {
		return nil, err
	}
	if p.Progress.Details != "" {
		if p.Progress.Details != progressFile {
			return nil, fmt.Errorf("неверный путь progress.details_file: %s", p.Progress.Details)
		}
		data, err := os.ReadFile(p.file(progressFile, ""))
		if err != nil {
			return nil, err
		}
		var saved progress
		if err = json.Unmarshal(data, &saved); err != nil {
			return nil, fmt.Errorf("%s: %w", progressFile, err)
		}
		p.Progress = saved
		p.Progress.Details = progressFile
	}
	if p.SteamAppID != "" {
		if proposed == nil {
			proposed, err = readSteamLines(root)
			if err != nil {
				return nil, err
			}
		}
		addSteamLines(p, proposed)
	}
	p.characterDefaults()
	if err = p.validate(stage); err != nil {
		return nil, err
	}
	if stage != "subtitles" {
		if err = p.loadSubtitles(); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *profile) loadSubtitles() error {
	if p.Subtitles == nil {
		return nil
	}
	refs, err := dispatch.ReadReferences(p.file("subtitles", ""), p.Subtitles.Episodes)
	p.references = refs
	return err
}
func (p *profile) file(dir, name string) string {
	return filepath.Join(p.root, dir, filepath.FromSlash(name))
}
func (p *profile) save() error {
	// Редактируется только узел progress: комментарии и порядок авторских настроек сохраняются.
	document := p.document
	root := *document.Content[0]
	root.Content = slices.Clone(root.Content)
	document.Content = []*yaml.Node{&root}
	data, err := json.Marshal(p.Progress)
	if err != nil {
		return err
	}
	if err = atomicWrite(p.file(progressFile, ""), data); err != nil {
		return err
	}
	summary := p.Progress
	summary.Details = progressFile
	summary.Lines, summary.Characters, summary.Transcripts, summary.FolderRuns = nil, nil, nil, nil
	var next yaml.Node
	if err := next.Encode(summary); err != nil {
		return err
	}
	var index int
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "progress" {
			index = i + 1
			break
		}
	}
	if index != 0 {
		var previous progress
		if root.Content[index].Decode(&previous) == nil && reflect.DeepEqual(previous, summary) {
			return nil
		}
		root.Content[index] = &next
	} else {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "progress"}, &next)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&document); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(p.root, "spec.yaml"), buf.Bytes()); err != nil {
		return err
	}
	p.document = document
	return nil
}
func signature(fields ...any) string {
	data, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	} // Входы — только строки, числа и спецификация упаковки.
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func hexID(s string, size int) bool {
	return len(s) == size && strings.Trim(s, "0123456789abcdef") == ""
}
