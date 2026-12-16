package dub

import (
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/poe2"
	vorbiscodec "github.com/jfreymuth/vorbis"
	"go.yaml.in/yaml/v3"
)

func decodePoE2(data []byte) (pcm16, error) {
	d := new(vorbiscodec.Decoder)
	voice, err := parseOgg(data, d.ReadHeader)
	if err != nil {
		return pcm16{}, err
	}
	if !d.HeadersRead() || d.Channels() < 1 || d.Channels() > 2 || d.SampleRate() < 8000 || d.SampleRate() > 96000 || voice.frames > uint64(d.SampleRate())*300 {
		return pcm16{}, fmt.Errorf("неверные параметры записи Vorbis")
	}
	return decodeSample(voice.payload, int(voice.frames), d)
}

func (g preparableGame) preparePoE2(ctx context.Context, root string) error {
	tmp, err := os.MkdirTemp("", "poe2-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	activity.Action(ctx, "Чтение индекса Bundles2")
	index, err := poe2.Open(ctx, g.Dir, tmp)
	if err != nil {
		return err
	}
	activity.Action(ctx, "Сопоставление диалогов первого акта")
	lines, err := index.Dialogue(ctx, g.Dir, tmp)
	if err != nil {
		return err
	}
	audio := filepath.Join(tmp, "audio")
	if err = os.Mkdir(audio, 0700); err != nil {
		return err
	}
	paths := make([]string, len(lines))
	for i, l := range lines {
		paths[i] = l.Path
	}
	activity.Action(ctx, "Извлечение оригиналов OGG")
	if err = index.Extract(ctx, g.Dir, audio, paths); err != nil {
		return err
	}
	p := newProfile(root)
	p.Version = 1
	p.Game = "Path of Exile 2 · Акт 1"
	p.SteamDir = g.Dir
	p.Characters = map[string]character{}
	file := packedFile{Format: poe2.Format, Target: poe2.IndexPath, SourceHash: index.Hash, Quality: 5, Samples: map[string]string{}}
	p.Package = packageSpec{Archive: "PoE2-Act1-RU.zip", Files: []packedFile{file}}
	if err = p.importPoE2(ctx, lines, audio, g.recipe.Address); err != nil {
		return err
	}
	p.characterDefaults()
	if err = p.validate("build"); err != nil {
		return err
	}
	raw, err := yaml.Marshal(&p.spec)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(root, "spec.yaml"), raw)
}

func (p *profile) importPoE2(ctx context.Context, lines []poe2.Line, audio, address string) error {
	refs := map[string]float64{}
	var buf strings.Builder
	report := csv.NewWriter(&buf)
	report.Comma = '\t'
	report.Write([]string{"ID", "Ключ", "Путь", "Состояние"})
	for i, l := range lines {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, prepareLabel, i, len(lines), l.ID)
		file := filepath.Join(audio, strconv.Itoa(i))
		status, err := p.importPoE2Line(l, file, address, refs)
		if err != nil {
			return fmt.Errorf("%s: %w", l.Path, err)
		}
		report.Write([]string{l.ID, l.Key, l.Path, status})
	}
	report.Flush()
	if err := report.Error(); err != nil {
		return err
	}
	if len(p.Lines) == 0 {
		return fmt.Errorf("нет подходящих реплик первого акта")
	}
	activity.Printf(ctx, "В профиль добавлено %d реплик, отложено %d. Подробности в poe2.tsv.\n", len(p.Lines), len(lines)-len(p.Lines))
	return atomicWrite(filepath.Join(p.root, "poe2.tsv"), []byte(buf.String()))
}

func (p *profile) importPoE2Line(l poe2.Line, file, address string, refs map[string]float64) (string, error) {
	if l.Review != "" {
		return l.Review, nil
	}
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return "Нет OGG в индексе", nil
	}
	if err != nil {
		return "", err
	}
	pcm, err := decodePoE2(data)
	if err != nil {
		return "", err
	}
	duration := float64(pcm.frames()) / float64(pcm.rate)
	if float64(utf8.RuneCountInString(l.English)) > duration*30 {
		return "Проверить длительность", nil
	}
	if err = saveOriginal(p, l.ID+".wav", pcm); err != nil {
		return "", err
	}
	texts := map[string]string{p.Paths.OriginalText: l.English, p.Paths.TranslateText: l.Russian}
	if l.Female != "" {
		texts["female"] = l.Female
		if address == "female" {
			texts[p.Paths.TranslateText] = l.Female
			texts["male"] = l.Russian
			delete(texts, "female")
		}
	}
	for dir, text := range texts {
		if text == "" {
			continue
		}
		if err = atomicWrite(p.file(dir, l.ID+".txt"), []byte(text+"\n")); err != nil {
			return "", err
		}
	}
	p.Lines = append(p.Lines, lineSpec{ID: l.ID, Character: l.Voice})
	p.Package.Files[0].Samples[l.Path] = l.ID
	score := math.Abs(duration-7) + 3*float64(pcm.channels-1)
	if prev, ok := refs[l.Voice]; !ok || score < prev {
		refs[l.Voice] = score
		p.Characters[l.Voice] = character{Reference: l.ID + ".wav"}
	}
	if l.Russian == "" {
		return "Нужен перевод", nil
	}
	return "Локализация", nil
}
