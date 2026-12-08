package dub

import (
	"context"

	"os"
	"path/filepath"
	"strings"
)

type cosyCheck struct {
	Sources string `json:"sources"`
	Input   string `json:"input"`
	Weights string `json:"weights"`
	Result  string `json:"result"`
}

type cosySourceSet struct {
	key   string
	found int
}

func (p *profile) cosyChecked(name string) bool {
	s := p.adapters[name]
	return s.Check != nil && s.Check.Weights == s.AdapterSHA && s.Check.Sources != "" && s.Check.Sources == p.cosySources[name].key
}

func (p *profile) saveCosyCheck(ctx context.Context, name string, s adapterState, input, reason string) (adapterState, error) {
	if err := ctx.Err(); err != nil {
		return s, err
	}
	s.Check = &cosyCheck{Sources: p.cosySources[name].key, Input: input, Weights: s.AdapterSHA, Result: reason}
	return s, saveJSON(filepath.Join(p.adapterDir(name), "state.json"), s)
}

func (p *profile) previousCosyResult(name string, c voiceCorpus, s adapterState) (string, error) {
	if s.Check != nil {
		if s.Check.Input == c.key && s.Check.Weights == s.AdapterSHA {
			return s.Check.Result, nil
		}
		return "", nil
	}
	// До появления отметки удачный результат хранился в state.json,
	// а при сохранении прежней LoRA программа записывала last-check.json.
	if s.Input == c.legacyKey || s.Input == c.key {
		return "LoRA обучена на этих исходниках", nil
	}
	var old corpusCheck
	err := readJSON(p.file(".game-dubbing", filepath.Join("cosy-corpora", name, "last-check.json")), &old)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if old.Input == c.legacyKey && old.Active == s.AdapterSHA {
		return old.Reason, nil
	}
	return "", nil
}

func (p *profile) needsCosyUpgrade(name string) bool {
	s := p.adapters[name]
	return s.AdapterSHA != "" && s.Clips < maxCosyClips && !p.cosyChecked(name)
}

func (p *profile) cosySourceKeys(ctx context.Context, wanted, cinema, overlap map[string]bool) (map[string]cosySourceSet, error) {
	type source struct {
		Audio, Text sourceStamp
		Cinema      bool
	}
	lines := map[string]map[string]source{}
	found := map[string]int{}
	for name := range wanted {
		lines[name] = map[string]source{}
	}
	for _, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !wanted[l.Character] {
			continue
		}
		audio, err := stampSource(p.file(p.Paths.Original, l.ID+".wav"))
		if err != nil {
			return nil, err
		}
		if audio == (sourceStamp{}) {
			continue
		}
		found[l.Character]++
		if overlap[l.ID] || l.ID+".wav" == p.Characters[l.Character].Reference {
			continue
		}
		txt, err := stampSource(p.file(p.Paths.OriginalText, l.ID+".txt"))
		if err != nil {
			return nil, err
		}
		lines[l.Character][l.ID] = source{audio, txt, cinema[l.ID]}
	}
	refs := signature(p.engine.corpusRecipe(), p.SourceLanguage, p.qualityReferences())
	keys := make(map[string]cosySourceSet, len(wanted))
	for name := range wanted {
		ref := p.Characters[name].Reference
		audio, err := stampSource(p.file(p.Paths.Original, ref))
		if err != nil {
			return nil, err
		}
		text, err := p.sourceText(strings.TrimSuffix(ref, ".wav"))
		if err != nil {
			return nil, err
		}
		keys[name] = cosySourceSet{key: signature(refs, ref, audio, text, lines[name]), found: found[name]}
	}
	return keys, nil
}
