package dub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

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
	stage := f.String("stage", "build", "Этап: status, characters, text, render, pack или build")
	steam := f.String("steam-dir", "", "Полный путь к установленной игре")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("запуск: dispatch-dub game Games/Dispatch [--stage status|characters|text|render|pack|build]")
	}
	switch *stage {
	case "status", "characters", "text", "render", "pack", "build":
	default:
		return fmt.Errorf("неизвестный этап %q", *stage)
	}
	return processGame(ctx, f.Arg(0), *stage, *steam)
}

func (p *profile) report() {
	s := p.Progress
	var ready int
	for _, state := range s.Characters {
		if state == "ready" {
			ready++
		}
	}
	fmt.Printf("%s — отпечатки голосов %d/%d\n", p.Game, ready, len(s.Characters))
	voiceLabels := map[string]string{"ready": "готов", "pending": "нужно создать", "blocked": "ошибка"}
	for _, name := range slices.Sorted(maps.Keys(s.Characters)) {
		fmt.Printf("  %s — %s\n", name, voiceLabels[s.Characters[name]])
	}
	if s.Total == 0 {
		fmt.Println("Реплики для сборки ещё не заданы.")
		return
	}
	archive := map[string]string{"ready": "готов", "pending": "ожидает сборки", "blocked": "ошибка сборки"}
	fmt.Printf("%s — перевод %d/%d (%.1f%%), озвучка %d/%d (%.1f%%), осталось %d. Архив %s.\n", p.Game, s.Translated, s.Total, s.TranslationPercent, s.Dubbed, s.Total, s.Percent, s.Pending, archive[s.Archive])
	for _, l := range p.Lines {
		state := s.Lines[l.ID]
		switch state.State {
		case "pending_source":
			fmt.Printf("  %s — нужна расшифровка\n", l.ID)
		case "pending_translation":
			fmt.Printf("  %s — нужен перевод\n", l.ID)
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
	s.Dubbed = 0
	for _, l := range s.Lines {
		if l.Translated {
			s.Translated++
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

func translationState(english, text string, old lineState) lineState {
	if text == "" {
		return lineState{State: "pending_translation"}
	}
	s := lineState{Translated: true, State: "pending_dub"}
	if old.GeneratedText != "" && old.GeneratedText == signature(text) {
		s.GeneratedText, s.TranslationSource = old.GeneratedText, old.TranslationSource
		if s.TranslationSource != signature(english) {
			s.Translated, s.State = false, "pending_translation"
		}
	}
	return s
}

func (p *profile) inspectLine(l lineSpec, old lineState) lineState {
	text, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		return lineState{State: "blocked", Problem: err.Error()}
	}
	english, err := p.sourceText(l.ID)
	if err != nil {
		return lineState{State: "blocked", Problem: err.Error(), GeneratedText: old.GeneratedText, TranslationSource: old.TranslationSource}
	}
	s := translationState(english, text, old)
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
	if p.needsTranscript(l.ID, english, text, original, old) {
		s.State = "pending_source"
		if s.GeneratedText != "" {
			s.Translated = false
		}
		return s
	}
	if !s.Translated {
		return s
	}
	voice := p.voices[l.Character]
	if voice.vector == nil {
		s.Input, s.Audio, s.Words = old.Input, old.Audio, old.Words
		return s
	}
	s.Input = signature("vosk-0.9/openvoice-v2/2", model, encoderSHA, l, english, text, original, voice.referenceHash, voice.fingerprintHash, c.Speaker)
	if old.Input != s.Input || old.Audio == "" || old.Words == "" {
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
	if p.allVoicesReady() && p.Progress.Pending == 0 && p.Progress.ArchiveInput == p.archiveInput() {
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

func translate(ctx context.Context, english string) (string, error) {
	rules := "Переведи игровую реплику на естественный русский язык. Сохрани смысл и интонацию. Верни одну строку перевода в массиве translation, без пояснений."
	arr := map[string]any{"type": "array", "minItems": 1, "maxItems": 1, "items": map[string]string{"type": "string"}}
	result, err := ask[string](ctx, rules, english, "translation", arr, 0.2, 42)
	if err != nil {
		return "", err
	}
	if len(result) != 1 || strings.IndexFunc(result[0], func(r rune) bool { return unicode.In(r, unicode.Cyrillic) }) < 0 {
		return "", errors.New("не получен русский перевод от GigaChat")
	}
	return strings.TrimSpace(result[0]), nil
}

func (p *profile) renderLine(ctx context.Context, l lineSpec, r *recorder) (lineState, error) {
	english, err := p.sourceText(l.ID)
	if err != nil {
		return lineState{}, err
	}
	text, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil {
		return lineState{}, err
	}
	if text == "" {
		return lineState{}, errors.New("нет готового перевода")
	}
	r.target = p.voices[l.Character].vector
	if r.target == nil {
		return lineState{}, fmt.Errorf("не подготовлен голос %s", l.Character)
	}
	r.speaker = p.Characters[l.Character].Speaker
	o := options{text: text, english: english, exactText: l.Exact, reference: p.file(p.Paths.Original, l.ID+".wav"), output: p.file(p.Paths.Translate, l.ID+".wav")}
	if err := os.MkdirAll(filepath.Dir(o.output), 0755); err != nil {
		return lineState{}, err
	}
	actual, err := render(ctx, o, r)
	if err != nil {
		return lineState{}, err
	}
	words := p.file(p.Paths.Translate, l.ID+".txt")
	if err = atomicWrite(words, []byte(actual+"\n")); err != nil {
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
	p.inspect()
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
		var r recorder
		defer r.close()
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
const audioStage = "Озвучка"

func (p *profile) processLines(ctx context.Context, stage string, work func(lineSpec) (lineState, error)) error {
	fmt.Printf("%s — %s\n", p.Game, stage)
	var failures []error
	for _, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		old := p.Progress.Lines[l.ID]
		if old.State == "ready" || stage == textStage && old.Translated && old.State == "pending_dub" {
			continue
		}
		fmt.Println(" ", l.ID)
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
