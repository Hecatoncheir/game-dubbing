package dub

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"game-dubbing/internal/dispatch"

	"github.com/spf13/pflag"
)

func runAllGames(ctx context.Context, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var roots []string
	var failures []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := filepath.Join(dir, entry.Name())
		p, err := readProfile(root, "build")
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root, err))
			continue
		}
		p.inspect()
		p.report()
		roots = append(roots, root)
	}
	if len(roots)+len(failures) == 0 {
		return fmt.Errorf("нет профилей игр в %s", dir)
	}
	for _, root := range roots {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := processGame(ctx, root, "build", ""); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root, err))
		}
	}
	return errors.Join(failures...)
}

func runGame(ctx context.Context, args []string) error {
	f := pflag.NewFlagSet("game", pflag.ContinueOnError)
	f.Usage = func() {
		fmt.Fprintln(os.Stderr, "Запуск: game-dubbing game Games/Название [--stage этап] [--steam-dir путь]")
		f.PrintDefaults()
	}
	stage := f.String("stage", "build", "Этап: status, subtitles, characters, text, adapt, render, pack или build")
	steam := f.String("steam-dir", "", "Полный путь к установленной игре")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("запуск: game-dubbing game Games/Dispatch [--stage status|subtitles|characters|text|adapt|render|pack|build]")
	}
	switch *stage {
	case "status", "subtitles", "characters", "text", "adapt", "render", "pack", "build":
	default:
		return fmt.Errorf("неизвестный этап %q", *stage)
	}
	return processGame(ctx, f.Arg(0), *stage, *steam)
}

func (p *profile) report() {
	s := p.Progress
	fmt.Printf("\n%s\n", p.Game)
	for _, row := range profileMeters(p) {
		fmt.Println("  " + row)
	}
	voiceLabels := map[string]string{"ready": "готов", "pending": "нужно создать", "blocked": "ошибка"}
	for _, name := range slices.Sorted(maps.Keys(s.Characters)) {
		fmt.Printf("  %s — %s\n", name, voiceLabels[s.Characters[name]])
	}
	if s.Total == 0 {
		fmt.Println("Реплики для сборки ещё не заданы.")
		return
	}
	fmt.Printf("  Архив · %s\n", archiveLabel(s.Archive))
	if s.Archive == "ready" {
		fmt.Println(" ", p.file(p.Paths.Dist, p.Package.Archive))
	}
	for _, l := range p.Lines {
		state := s.Lines[l.ID]
		switch state.State {
		case "pending_source":
			fmt.Printf("  %s — нужна расшифровка\n", l.ID)
		case "pending_translation":
			fmt.Printf("  %s — нужен перевод\n", l.ID)
		case "pending_adaptation":
			fmt.Printf("  %s — нужен текст для дубляжа\n", l.ID)
		case "pending_dub":
			fmt.Printf("  %s — нужна озвучка\n", l.ID)
		case "blocked":
			fmt.Printf("  %s — %s\n", l.ID, state.Problem)
		}
	}
}

func (p *profile) summarize() {
	s := &p.Progress
	s.Total = len(p.Lines)
	s.Translated = 0
	s.Adapted = 0
	s.Dubbed = 0
	for _, l := range s.Lines {
		if l.Translated {
			s.Translated++
		}
		if l.Adapted {
			s.Adapted++
		}
		if l.State == "ready" {
			s.Dubbed++
		}
	}
	s.Pending = s.Total - s.Dubbed
	percentage := func(n int) float64 {
		if s.Total == 0 {
			return 0
		}
		return math.Round(1000*float64(n)/float64(s.Total)) / 10
	}
	s.Percent = percentage(s.Dubbed)
	s.TranslationPercent = percentage(s.Translated)
}
func readTextFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func translationState(text, official string, old lineState) lineState {
	s := lineState{State: "pending_translation", Official: official != "", AdaptSource: old.AdaptSource}
	if text == "" {
		return s
	}
	if old.GeneratedText != "" && old.GeneratedText == signature(text) {
		s.GeneratedText, s.TranslationSource = old.GeneratedText, old.TranslationSource
	}
	s.Translated, s.State = true, "pending_dub"
	return s
}

func (p *profile) inspectLine(l lineSpec, old lineState) lineState {
	text, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		return lineState{State: "blocked", Problem: err.Error(), AdaptSource: old.AdaptSource}
	}
	english, err := p.sourceText(l.ID)
	if err != nil {
		return lineState{State: "blocked", Problem: err.Error(), GeneratedText: old.GeneratedText, TranslationSource: old.TranslationSource, AdaptSource: old.AdaptSource}
	}
	s := translationState(text, p.references.Russian(l.ID, english), old)
	c := p.Characters[l.Character]
	original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		s.State = "blocked"
		s.Problem = err.Error()
		return s
	}
	if t, ok := p.Progress.Transcripts[l.ID]; ok && english != "" && t.Text != signature(english) {
		delete(p.Progress.Transcripts, l.ID)
	}
	if !s.Translated && !s.Official && p.needsTranscript(l.ID, english, original) {
		s.State = "pending_source"
		return s
	}
	if !s.Translated {
		return s
	}
	prepared, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		s.State, s.Problem = "blocked", err.Error()
		return s
	}
	key := p.adaptationKey(l, text, original)
	s.Adapted = prepared != "" && (old.AdaptSource == "" || old.AdaptSource == key)
	if s.Adapted {
		s.AdaptSource = key
	} else {
		s.State = "pending_adaptation"
	}
	voice := p.voices[l.Character]
	if !s.Adapted || voice.vector == nil {
		s.Input, s.Audio, s.Words = old.Input, old.Audio, old.Words
		s.PhoneticSpelling = old.PhoneticSpelling
		return s
	}
	// Сохраняем совместимость с контрольными суммами дублей из версий до дословной озвучки.
	l.Exact = l.Exact || s.Official
	s.Input = signature("vosk-0.9/openvoice-v2/2", model, encoderSHA, l, english, prepared, original, voice.referenceHash, voice.fingerprintHash, c.Speaker)
	if spoken := p.spokenText(prepared); spoken != prepared {
		s.Input = signature(s.Input, spoken)
	}
	if old.Input != s.Input || old.Audio == "" || old.Words == "" {
		return s
	}
	if !old.PhoneticSpelling && old.Words != fmt.Sprintf("%x", sha256.Sum256([]byte(prepared+"\n"))) {
		return s
	}
	wav, err := fileDigest(p.file(p.Paths.Translate, l.ID+".wav"))
	if err != nil || wav != old.Audio {
		return s
	}
	words, err := fileDigest(p.file(p.Paths.Translate, l.ID+".txt"))
	if err != nil || words != old.Words {
		return s
	}
	s.Audio = wav
	s.Words = words
	s.PhoneticSpelling = old.PhoneticSpelling
	s.State = "ready"
	return s
}

func (p *profile) inspect() {
	p.inspectVoices()
	old := p.Progress.Lines
	p.Progress.Lines = map[string]lineState{}
	for _, l := range p.Lines {
		p.Progress.Lines[l.ID] = p.inspectLine(l, old[l.ID])
	}
	p.summarize()
	p.Progress.Archive = "pending"
	if p.allVoicesReady() && p.Progress.Pending == 0 && p.Progress.ArchiveInput != "" && p.Progress.ArchiveInput == p.archiveInput() {
		h, e := fileDigest(p.file(p.Paths.Dist, p.Package.Archive))
		if e == nil && h == p.Progress.ArchiveHash {
			p.Progress.Archive = "ready"
		}
	}
}

func (p *profile) sourceText(id string) (string, error) {
	text, err := readTextFile(p.file(p.Paths.OriginalText, id+".txt"))
	if os.IsNotExist(err) {
		return "", nil
	}
	return text, err
}

func (p *profile) renderLine(ctx context.Context, l lineSpec, r *recorder) (lineState, error) {
	text, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil {
		return lineState{}, err
	}
	if text == "" {
		return lineState{}, errors.New("нет подготовленного текста для дубляжа")
	}
	r.target = p.voices[l.Character].vector
	if r.target == nil {
		return lineState{}, fmt.Errorf("не подготовлен голос %s", l.Character)
	}
	r.speaker = p.Characters[l.Character].Speaker
	o := options{text: p.spokenText(text), reference: p.file(p.Paths.Original, l.ID+".wav"), output: p.file(p.Paths.Translate, l.ID+".wav")}
	if err := os.MkdirAll(filepath.Dir(o.output), 0755); err != nil {
		return lineState{}, err
	}
	if err := render(ctx, o, r); err != nil {
		return lineState{}, err
	}
	words := p.file(p.Paths.Translate, l.ID+".txt")
	spoken := r.frontend.readingFor(o.text)
	if err = atomicWrite(words, []byte(spoken+"\n")); err != nil {
		return lineState{}, err
	}
	s := p.inspectLine(l, p.Progress.Lines[l.ID])
	if s.Input == "" {
		return s, fmt.Errorf("не удалось подтвердить исходные файлы %s", l.ID)
	}
	s.Audio, err = fileDigest(o.output)
	if err != nil {
		return s, err
	}
	s.Words, err = fileDigest(words)
	if err != nil {
		return s, err
	}
	s.State = "ready"
	s.PhoneticSpelling = spoken != text
	return s, nil
}

func processGame(ctx context.Context, root, stage, steam string) error {
	lock, err := os.Open(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("профиль занят: %w", err)
	}
	p, err := readProfile(root, stage)
	if err != nil {
		return err
	}
	if stage == "subtitles" {
		return p.importSubtitles(ctx, steam, p.Subtitles.Episodes)
	}
	p.inspect()
	if stage == missingSubtitleStage {
		_, err := p.importMissingSubtitles(ctx, steam)
		return err
	}
	if stage == "status" {
		p.report()
		return p.save()
	}
	for _, dir := range p.Paths.dirs() {
		if err := os.MkdirAll(p.file(dir, ""), 0755); err != nil {
			return err
		}
	}
	err = p.processStages(ctx, stage, steam)
	p.report()
	return errors.Join(err, p.save())
}

func (p *profile) processStages(ctx context.Context, stage, steam string) error {
	if stage == "text" || stage == "adapt" || stage == "render" || stage == "build" {
		imported, err := p.importMissingSubtitles(ctx, steam)
		if err != nil {
			return err
		}
		if imported {
			if err := p.loadSubtitles(); err != nil {
				return err
			}
			p.inspect()
		}
	}
	if stage != "pack" {
		if err := p.prepareVoices(ctx); err != nil {
			return err
		}
		if stage == "characters" {
			return nil
		}
		var asr transcriber
		if err := p.processLines(ctx, textStage, func(l lineSpec) (lineState, error) { return p.prepareText(ctx, l, &asr) }); err != nil {
			return err
		}
		if stage == "text" {
			return nil
		}
		r := recorder{timingOnly: stage == "adapt"}
		defer r.close()
		if err := p.processLines(ctx, adaptStage, func(l lineSpec) (lineState, error) { return p.adaptLine(ctx, l, &r) }); err != nil || stage == "adapt" {
			return err
		}
		if err := p.processLines(ctx, audioStage, func(l lineSpec) (lineState, error) { return p.renderLine(ctx, l, &r) }); err != nil {
			return err
		}
		if stage == "render" {
			return nil
		}
	}
	if !p.allVoicesReady() || p.Progress.Pending != 0 {
		return fmt.Errorf("для упаковки нужны все голоса и реплики, осталось озвучить %d", p.Progress.Pending)
	}
	if err := p.pack(ctx, steam); err != nil {
		p.Progress.Archive = "blocked"
		return err
	}
	return nil
}

const textStage = "Тексты"
const adaptStage = "Текст для дубляжа"
const audioStage = "Озвучка"

func (p *profile) processLines(ctx context.Context, stage string, work func(lineSpec) (lineState, error)) error {
	fmt.Printf("%s — %s\n", p.Game, stage)
	var failures []error
	for i, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		old := p.Progress.Lines[l.ID]
		if old.State == "ready" || stage == textStage && old.Translated && old.State != "blocked" || stage == adaptStage && old.Adapted && old.State != "blocked" {
			continue
		}
		fmt.Printf("  [%d/%d] %s · %s\n", i+1, len(p.Lines), l.Character, l.ID)
		state, err := work(l)
		if err == nil && state.State == "blocked" {
			err = errors.New(state.Problem)
		}
		if err != nil {
			state = p.inspectLine(l, p.Progress.Lines[l.ID])
			state.State, state.Problem = "blocked", err.Error()
			failures = append(failures, fmt.Errorf("%s: %w", l.ID, err))
		}
		p.Progress.Lines[l.ID] = state
		p.summarize()
		if err := p.save(); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}

func (p *profile) importSubtitles(ctx context.Context, steam string, episodes []int) error {
	dir, err := p.steamPath(steam)
	if err != nil {
		return err
	}
	samples := map[int][]dispatch.Sample{}
	for _, file := range p.Package.Files {
		for name, id := range file.Samples {
			first, _, ok := strings.Cut(id, "/")
			if !ok || !strings.HasPrefix(first, "episode-") {
				continue
			}
			ep, err := strconv.Atoi(strings.TrimPrefix(first, "episode-"))
			if err != nil || !slices.Contains(episodes, ep) {
				continue
			}
			if !localPath(id) || !localPath(p.Paths.OriginalText) {
				return fmt.Errorf("недопустимый путь к исходному тексту %q", id)
			}
			original, err := p.sourceText(id)
			if err != nil {
				return err
			}
			key := p.Subtitles.LineKeys[name]
			explicit := key != ""
			if !explicit {
				key = name
			}
			samples[ep] = append(samples[ep], dispatch.Sample{Line: id, Key: key, Original: original, Explicit: explicit})
		}
	}
	return dispatch.Import(ctx, dir, p.file("subtitles", ""), episodes, samples)
}

func (p *profile) missingSubtitles() ([]int, error) {
	if p.Subtitles == nil || p.Progress.Total > 0 && p.Progress.Translated == p.Progress.Total {
		return nil, nil
	}
	var missing []int
	for _, ep := range p.Subtitles.Episodes {
		path := p.file("subtitles", fmt.Sprintf("episode-%02d.tsv", ep))
		stat, err := os.Stat(path)
		switch {
		case os.IsNotExist(err):
			missing = append(missing, ep)
		case err != nil:
			return nil, err
		case !stat.Mode().IsRegular():
			return nil, fmt.Errorf("ожидался файл %s", path)
		case stat.Size() == 0:
			return nil, fmt.Errorf("таблица %s пуста", path)
		}
	}
	return missing, nil
}

const missingSubtitleStage = "missing-subtitles"

func (p *profile) importMissingSubtitles(ctx context.Context, steam string) (bool, error) {
	missing, err := p.missingSubtitles()
	if err != nil || len(missing) == 0 {
		return false, err
	}
	err = p.importSubtitles(ctx, steam, missing)
	return err == nil, err
}
