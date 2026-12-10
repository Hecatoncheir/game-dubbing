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
	"strconv"
	"strings"
	"time"

	"game-dubbing/internal/dispatch"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
	"github.com/spf13/pflag"
)

func runAllGames(ctx context.Context, dir, stage string) error {
	return withStageRAM(ctx, stage, func(ctx context.Context) error { return processGames(ctx, dir, stage) })
}

func processGames(ctx context.Context, dir, stage string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var roots []string
	var failures []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if !profileDirectory(entry) {
			continue
		}
		root := filepath.Join(dir, entry.Name())
		p, err := readProfile(root, stage)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root, err))
			continue
		}
		if !activity.Enabled(ctx) {
			if err := p.inspect(ctx); err != nil {
				return errors.Join(append(failures, err)...)
			}
			p.report()
		}
		roots = append(roots, root)
	}
	if len(roots)+len(failures) == 0 {
		return fmt.Errorf("нет профилей игр в %s", dir)
	}
	for _, root := range roots {
		if err := nextUnit(ctx); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := processProfile(ctx, root, stage, ""); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root, err))
			if errors.Is(err, errVRAM) || errors.Is(err, errRAM) {
				break
			}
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
	stage := f.String("stage", "build", "Этап: status, review, subtitles, characters, lora, lora-upgrade, text, stress, adapt, render, pack или build")
	actor := f.String("character", "", "Персонаж для этапа lora-upgrade (по умолчанию все с готовой LoRA)")
	steam := f.String("steam-dir", "", "Полный путь к установленной игре")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("запуск: game-dubbing game Games/Dispatch [--stage status|review|subtitles|characters|lora|lora-upgrade|text|stress|adapt|render|pack|build]")
	}
	if *actor != "" && *stage != improveStage {
		return fmt.Errorf("--character используется для этапа %s", improveStage)
	}
	switch *stage {
	case improveStage:
		return improveGame(ctx, f.Arg(0), *actor)
	case "review":
		return printReview(ctx, f.Arg(0))
	case "status", "subtitles", "characters", "lora", "text", "stress", "adapt", "render", "pack", "build":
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
	if s.Total == 0 && p.Package.Tree == "" {
		fmt.Println("Реплики для сборки ещё не заданы.")
		return
	}
	fmt.Printf("  Архив · %s\n", archiveLabel(s.Archive))
	if s.archiveCurrent() {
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
	s.PresetEngine = old.PresetEngine
	original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		s.State = "blocked"
		s.Problem = err.Error()
		return s
	}
	if p.originalHashes != nil {
		p.originalHashes[l.ID] = original
	}
	if t, ok := p.Progress.Transcripts[l.ID]; ok && english != "" && t.Text != signature(english) {
		delete(p.Progress.Transcripts, l.ID)
	}
	s, prepared := p.inspectPrepared(l, s, english, text, original)
	if s.Adapted && old.AccentText != "" && (old.AccentText == accentSignature(prepared) || old.AccentText == signature(legacyAccentVersion, prepared)) {
		s.AccentText = accentSignature(prepared)
	}
	if old.UseOriginal {
		if old.Audio == original {
			wav, err := fileDigest(p.file(p.Paths.Translate, l.ID+".wav"))
			if err == nil && wav == original {
				s.Audio, s.State, s.Problem, s.MaxSpeed = wav, "ready", "", 1
				s.UseOriginal, s.Reviewed = true, true
			}
		}
		return s
	}
	if !s.Translated || s.State == "blocked" {
		return s
	}
	if s.Input == "" {
		s.Input, s.Audio, s.Words = old.Input, old.Audio, old.Words
		s.PhoneticSpelling = old.PhoneticSpelling
		s.MaxSpeed, s.Reviewed, s.Delivery = old.MaxSpeed, old.Reviewed, old.Delivery
		s.TimingReview = old.TimingReview
		return s
	}
	retained := old.PendingAccentInput == s.Input && s.AccentText != ""
	if (!retained && old.Input != s.Input) || old.Audio == "" || old.Words == "" {
		return s
	}
	if !retained && !old.PhoneticSpelling && old.Words != textDigest([]byte(prepared+"\n")) {
		return s
	}
	wav, err := fileDigest(p.file(p.Paths.Translate, l.ID+".wav"))
	if err != nil || wav != old.Audio {
		return s
	}
	s.Audio = wav
	s.Words = old.Words
	s.PhoneticSpelling = retained || old.PhoneticSpelling
	s.State = "ready"
	s.MaxSpeed, s.Reviewed, s.Delivery = old.MaxSpeed, old.Reviewed, old.Delivery
	s.TimingReview = old.TimingReview
	return s
}

func (p *profile) inspectPrepared(l lineSpec, s lineState, english, text, original string) (lineState, string) {
	if !s.Translated && !s.Official && p.needsTranscript(l.ID, english, original) {
		s.State = "pending_source"
	}
	// Ранее озвученный вручную подготовленный TXT может быть единственным переводом.
	key := p.adaptationKey(l, text, original)
	if !s.Translated && s.AdaptSource != key {
		return s, ""
	}
	prepared, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		s.State, s.Problem = "blocked", err.Error()
		return s, ""
	}
	s.Adapted = prepared != "" && (s.AdaptSource == "" || s.AdaptSource == key) && !addedDubEcho(text, prepared)
	if s.Adapted {
		s.Translated, s.State = true, "pending_dub"
		s.AdaptSource = key
	} else if s.Translated {
		s.State = "pending_adaptation"
	}
	if s.Adapted && (p.engine.presetVoice() || s.PresetEngine != "" || p.voices[l.Character].vector != nil) {
		s.Input = p.lineInput(l, english, prepared, original, s.Official, s.PresetEngine)
	}
	return s, prepared
}

func (p *profile) lineInput(l lineSpec, english, prepared, original string, official bool, preset string) string {
	if preset == "" {
		return p.renderInput(l, english, prepared, original, official)
	}
	voice := ""
	if preset == models.Piper {
		voice = p.piperVoice(l.Character)
	}
	return signature("готовый голос v1", preset, voice, l, english, prepared, p.spokenText(prepared), original, official)
}

// Ключ исходников остаётся совместимым с готовыми дублями из предыдущих версий.
func (p *profile) renderInput(l lineSpec, english, prepared, original string, official bool) string {
	voice := p.voices[l.Character]
	l.Exact = l.Exact || official
	input := signature("vosk-0.9/openvoice-v2/rhythm-stress-1", model, encoderSHA, l, english, prepared, original, voice.referenceHash, voice.fingerprintHash, p.Characters[l.Character].Speaker)
	if spoken := p.spokenText(prepared); spoken != prepared {
		return signature(input, spoken)
	}
	return input
}

func (p *profile) inspect(ctx context.Context) error {
	p.engine = engineFrom(ctx)
	p.inspectVoices()
	p.originalHashes = map[string]string{}
	lines := make(map[string]lineState, len(p.Lines))
	report := activity.CheckReporter(ctx)
	for i, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		lines[l.ID] = p.inspectLine(l, p.Progress.Lines[l.ID])
		if report != nil {
			report("", float64(i+1)/float64(len(p.Lines)))
		}
	}
	p.Progress.Lines = lines
	p.summarize()
	p.Progress.Archive = "pending"
	if p.Progress.ArchiveInput != "" {
		plan, err := p.archivePlan(ctx, lines)
		if err == nil && p.Progress.ArchiveInput == plan.input {
			h, err := fileDigest(p.file(p.Paths.Dist, p.Package.Archive))
			if err == nil && h == p.Progress.ArchiveHash {
				p.Progress.Archive = plan.status(len(p.Lines))
			}
		}
	}
	return ctx.Err()
}

func (p *profile) sourceText(id string) (string, error) {
	text, err := readTextFile(p.file(p.Paths.OriginalText, id+".txt"))
	if os.IsNotExist(err) {
		return "", nil
	}
	return text, err
}

func (p *profile) renderPreparedLine(ctx context.Context, l lineSpec, old lineState, tone *recorder) (lineState, error) {
	text, err := readTextFile(p.file(p.Paths.DubText, l.ID+".txt"))
	if err != nil {
		return lineState{}, err
	}
	if text == "" {
		return lineState{}, errors.New("нет подготовленного текста для дубляжа")
	}
	s := p.inspectLine(l, old)
	if s.Input == "" || !s.Adapted || s.State == "blocked" {
		return s, fmt.Errorf("не удалось подтвердить исходные файлы %s: %s", l.ID, s.Problem)
	}
	output := p.file(p.Paths.Translate, l.ID+".wav")
	var delivery deliveryMode
	var timing takeTiming
	spoken, speed, err := p.recordTake(ctx, l, text, output, options{delivery: &delivery, tone: tone, timing: &timing})
	if err != nil {
		return lineState{}, err
	}
	engine := engineFrom(ctx)
	preset := presetEngineID(engine.id())
	if s.PresetEngine != preset || timing.revised != "" {
		s.PresetEngine = preset
		s = p.inspectLine(l, s)
	}
	if timing.revised != "" {
		text = timing.revised
		s.AccentText = accentSignature(text)
	}
	s.Audio, err = fileDigest(output)
	if err != nil {
		return s, err
	}
	s.Words = textDigest([]byte(spoken + "\n"))
	s.State = "ready"
	s.PhoneticSpelling = spoken != text
	s.MaxSpeed, s.Reviewed, s.Delivery = speed, false, delivery
	s.TimingReview = timing.review
	if reason := reviewReason(speed, delivery, timing.review); reason != "" {
		activity.Printf(ctx, "Требуют прослушивания · %s · %s\n", l.ID, reason)
	}
	return s, nil
}

func (p *profile) recordTake(ctx context.Context, l lineSpec, text, output string, o options) (string, float64, error) {
	ctx = withChatVoices(ctx, p, o.tone)
	defer beginLineMemory(ctx, l.ID)()
	if err := os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return "", 0, err
	}
	dir, err := os.MkdirTemp(filepath.Dir(output), ".dub-")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(dir)
	o.text = p.spokenText(text)
	o.reference = p.file(p.Paths.Original, l.ID+".wav")
	o.output = output
	o.english, err = p.sourceText(l.ID)
	if err != nil {
		return "", 0, err
	}
	o.previous, err = p.synthesizeTake(ctx, l, o, dir)
	if err != nil {
		return "", 0, err
	}
	speed := 1.0
	o.maxSpeed = &speed
	// Ручную пробу подгоняем к оригиналу с заданной формулировкой.
	if o.timing == nil {
		err = render(ctx, o)
		return o.text, speed, err
	}
	o.output = filepath.Join(dir, "finished.wav")
	if err := p.renderTimedTake(ctx, l, text, o, dir); err != nil {
		return "", 0, err
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	txt := p.file(p.Paths.DubText, l.ID+".txt")
	current, err := readTextFile(txt)
	if err != nil {
		return "", 0, err
	}
	if current != text {
		return "", 0, errors.New("текст изменился во время синтеза, требуется повторная озвучка")
	}
	if o.timing.revised != "" {
		// После прерывания между двумя заменами контрольные суммы прежнего
		// состояния не совпадут и следующий запуск закончит эту реплику.
		o.text = o.timing.revised
		if err := atomicWrite(txt, []byte(o.text+"\n")); err != nil {
			return "", 0, err
		}
	}
	if err := os.Rename(o.output, output); err != nil {
		return "", 0, err
	}
	activity.Printf(ctx, "Озвучено «%s». Сохранено %d отсчётов в %s.\n", o.text, o.timing.frames, output)
	return o.text, speed, nil
}

// Кодек Qwen 12Hz выдаёт 80 мс звука за кадр. Если модель исчерпала
// лимит, повтор с тем же seed воспроизвёл бы тот же незавершённый дубль.
func qwenTake(ctx context.Context, dir string, frames int, synthesize func(path string, seed int) error) (string, error) {
	seeds := [...]int{43, 44, 45}
	for i, seed := range seeds {
		if err := context.Cause(ctx); err != nil {
			return "", err
		}
		if i > 0 {
			activity.Retryf(ctx, "Qwen3-TTS · достигнут лимит %d кадров · попытка %d/%d с seed=%d\n", frames, i+1, len(seeds), seed)
		}
		path := filepath.Join(dir, fmt.Sprintf("voice-%d.wav", seed))
		if err := synthesize(path, seed); err != nil {
			return "", err
		}
		raw, err := probe(ctx, path)
		if err != nil {
			return "", err
		}
		if raw.Frames*1000 < int64(frames)*80*int64(raw.Rate) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w: Qwen3-TTS достигла ограничения длины (%d кадров) во всех %d попытках", errUnusableTake, frames, len(seeds))
}

func processGame(ctx context.Context, root, stage, steam string) error {
	return withStageRAM(ctx, stage, func(ctx context.Context) error { return processProfile(ctx, root, stage, steam) })
}

func processProfile(ctx context.Context, root, stage, steam string) error {
	return processProfileInFolder(ctx, root, stage, steam, "")
}

func processProfileInFolder(ctx context.Context, root, stage, steam, folder string) (result error) {
	if stage == "lora" && engineFrom(ctx).presetVoice() {
		return fmt.Errorf("%s использует готовые голоса и не поддерживает этап lora", engineFrom(ctx))
	}
	if stage == "lora" && engineFrom(ctx) == sileroTTS {
		return errors.New("Silero использует отпечатки OpenVoice V2. Выберите этап characters или движок с поддержкой LoRA")
	}
	activity.Log(ctx, "Операция с профилем", "профиль", root, "этап", stage, "устройство", models.DeviceFrom(ctx))
	defer func() {
		activity.Log(ctx, "Завершение операции", "профиль", root, "этап", stage, "ошибка", result)
	}()
	activity.Send(ctx, activity.Event{Game: filepath.Clean(root), Message: "Проверка профиля"})
	p, lock, err := lockProfile(root, stage)
	if err != nil {
		return err
	}
	defer lock.Close()
	if stage == "subtitles" {
		return p.importSubtitles(ctx, steam, p.Subtitles.Episodes)
	}
	if err := p.migrateSpokenTexts(ctx); err != nil {
		return err
	}
	if err := p.inspect(ctx); err != nil {
		return err
	}
	if folder != "" {
		found := false
		p.focus = []lineSpec{}
		for _, l := range p.Lines {
			if inFolder(l.ID, folder) {
				found = true
				if p.Progress.Lines[l.ID].State != "ready" {
					p.focus = append(p.focus, l)
				}
			}
		}
		if !found {
			return fmt.Errorf("в директории %s нет реплик профиля", folder)
		}
		if len(p.focus) == 0 {
			return p.save()
		}
	}
	if speeds, err := p.loggedSpeeds(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		activity.Printf(ctx, "Не удалось прочитать старые замеры темпа: %v\n", err)
	} else {
		for id, speed := range speeds {
			s := p.Progress.Lines[id]
			s.MaxSpeed = speed
			p.Progress.Lines[id] = s
		}
	}
	if stage == missingSubtitleStage {
		_, err := p.importMissingSubtitles(ctx, steam)
		return err
	}
	if stage == "status" {
		p.report()
		return p.save()
	}
	if p.treeOnly() && (stage == "build" || stage == "pack") {
		return errors.Join(p.processStages(ctx, "pack", steam), p.save())
	}
	for _, dir := range p.Paths.dirs() {
		if err := os.MkdirAll(p.file(dir, ""), 0755); err != nil {
			return err
		}
	}
	err = p.processStages(ctx, stage, steam)
	if activity.Canceled(nextUnit(ctx)) {
		activity.Action(ctx, savingOnExit)
	}
	if !activity.Enabled(ctx) && ctx.Err() == nil {
		p.report()
	}
	return errors.Join(err, p.save())
}

func (p *profile) processStages(ctx context.Context, stage, steam string) error {
	if err := nextUnit(ctx); err != nil {
		return err
	}
	if stage == "build" && p.focus == nil && !p.engine.presetVoice() {
		if err := p.checkVoiceReferences(ctx); err != nil {
			return err
		}
	}
	if stage == "text" || stage == "adapt" || stage == "render" || stage == "build" {
		imported, err := p.importMissingSubtitles(ctx, steam)
		if err != nil {
			return err
		}
		if imported {
			if err := p.loadSubtitles(); err != nil {
				return err
			}
			if err := p.inspect(ctx); err != nil {
				return err
			}
		}
	}
	if stage != "pack" {
		progress := func() int {
			return p.readyVoices() + p.Progress.Translated + p.Progress.Adapted + p.Progress.Dubbed
		}
		err := resumeOnVRAM(ctx, progress, func(ctx context.Context) error { return p.processModels(ctx, stage) })
		if err != nil || stage != "build" {
			return err
		}
	}
	if err := nextUnit(ctx); err != nil {
		return err
	}
	if err := p.pack(ctx, steam); err != nil {
		err = activity.CommandError(ctx, err)
		if !activity.Canceled(err) && !errors.Is(context.Cause(ctx), errRAM) {
			p.Progress.Archive = "blocked"
		}
		return err
	}
	return nil
}

func (p *profile) processModels(ctx context.Context, stage string) error {
	defer p.closeCosy()
	if stage == "stress" {
		return p.markPrepared(ctx)
	}
	if stage == "adapt" && p.Progress.Adapted < len(p.Lines) {
		// Для замеров используем готовый адаптер или образец без дополнительного обучения.
		if err := p.indexCorpora(ctx); err != nil {
			return err
		}
	}
	var speakers []string
	if p.focus != nil {
		set := map[string]bool{}
		for _, l := range p.focus {
			if p.Progress.Lines[l.ID].State != "ready" {
				set[l.Character] = true
			}
		}
		if len(set) == 0 {
			return nil
		}
		speakers = slices.Sorted(maps.Keys(set))
	}
	if err := p.prepareStageAdapters(ctx, stage, speakers); err != nil || stage == "lora" {
		return err
	}
	var err error
	if p.focus != nil {
		err = p.prepareFolderVoices(ctx, speakers)
	} else if stage == "characters" || !p.engine.presetVoice() {
		err = p.prepareVoices(ctx)
	}
	if err != nil || stage == "characters" {
		return err
	}
	var asr transcriber
	translate := lineStep{textStage, func(l lineSpec) (lineState, error) { return p.prepareText(ctx, l, &asr) }}
	if err := p.processLines(ctx, translate); err != nil || stage == "text" {
		return err
	}
	if err := p.markPrepared(ctx); err != nil {
		return err
	}
	return p.processSpeech(ctx, stage)
}

const accentStage = "Ударения"
const textStage = "Тексты"
const adaptStage = "Текст для дубляжа"
const audioStage = "Озвучка"

type lineStep struct {
	stage string
	run   func(lineSpec) (lineState, error)
}

func (p *profile) processSpeech(ctx context.Context, stage string) error {
	var r recorder
	defer r.close()
	adapt := lineStep{adaptStage, func(l lineSpec) (lineState, error) {
		return p.adaptLine(ctx, l, &r, stage != "adapt")
	}}
	record := lineStep{audioStage, func(l lineSpec) (lineState, error) {
		r.releaseGrowingSessions(ctx)
		return p.renderPreparedLine(ctx, l, p.Progress.Lines[l.ID], &r)
	}}
	if stage == "build" || p.focus != nil {
		return p.processLines(ctx, adapt, record)
	}
	if err := p.processLines(ctx, adapt); err != nil || stage == "adapt" {
		return err
	}
	return p.processLines(ctx, record)
}

func (step lineStep) needed(s lineState) bool {
	if step.stage == accentStage {
		return s.Adapted && s.AccentText == ""
	}
	if s.UseOriginal {
		return false
	}
	if s.State == "blocked" {
		return true
	}
	switch step.stage {
	case textStage:
		return !s.Translated
	case adaptStage:
		return !s.Adapted
	default:
		return s.State != "ready"
	}
}

func (p *profile) workLines() []lineSpec {
	if p.focus != nil {
		return p.focus
	}
	return p.Lines
}
func (p *profile) lineCount(stage string) int {
	if p.focus != nil {
		count := 0
		for _, l := range p.focus {
			s := p.Progress.Lines[l.ID]
			if (stage != accentStage || s.Adapted) && !(lineStep{stage: stage}).needed(s) {
				count++
			}
		}
		return count
	}
	switch stage {
	case accentStage:
		n := 0
		for _, s := range p.Progress.Lines {
			if s.AccentText != "" {
				n++
			}
		}
		return n
	case textStage:
		return p.Progress.Translated
	case adaptStage:
		return p.Progress.Adapted
	default:
		return p.Progress.Dubbed
	}
}

func (p *profile) lineTotal(stage string) int {
	if stage == accentStage {
		if p.focus != nil {
			n := 0
			for _, l := range p.focus {
				if p.Progress.Lines[l.ID].Adapted {
					n++
				}
			}
			return n
		}
		return p.Progress.Adapted
	}
	return len(p.workLines())
}

func (p *profile) processLines(ctx context.Context, steps ...lineStep) error {
	names := make([]string, len(steps))
	for i, step := range steps {
		names[i] = step.stage
		activity.Step(ctx, step.stage, p.lineCount(step.stage), p.lineTotal(step.stage), "")
	}
	activity.Printf(ctx, "%s — %s\n", p.Game, strings.Join(names, " → "))
	var failures []error
	for i, l := range p.workLines() {
		for _, step := range steps {
			if err := nextUnit(ctx); err != nil {
				return errors.Join(append(failures, err)...)
			}
			if !step.needed(p.Progress.Lines[l.ID]) {
				continue
			}
			start := time.Now()
			workErr := p.runLineStep(ctx, step, l, i)
			if err := p.save(); err != nil {
				return errors.Join(workErr, err)
			}
			activity.Log(ctx, "Прогресс сохранён", "этап", step.stage, "реплика", l.ID, "состояние", p.Progress.Lines[l.ID].State,
				"время", time.Since(start).Round(time.Millisecond), "ошибка", workErr)
			activity.Saved(ctx, step.stage, l.ID, workErr)
			activity.Step(ctx, step.stage, p.lineCount(step.stage), p.lineTotal(step.stage), "")
			if workErr != nil {
				failures = append(failures, fmt.Errorf("%s: %w", l.ID, workErr))
				if errors.Is(workErr, models.ErrDeviceUnavailable) || errors.Is(workErr, errRAM) {
					return errors.Join(failures...)
				}
				break
			}
		}
	}
	return errors.Join(failures...)
}

func (p *profile) runLineStep(ctx context.Context, step lineStep, l lineSpec, index int) error {
	activity.Step(ctx, step.stage, p.lineCount(step.stage), p.lineTotal(step.stage), l.Character+" · "+l.ID)
	activity.Printf(ctx, "  [%d/%d] %s · %s · %s\n", index+1, len(p.workLines()), step.stage, l.Character, l.ID)
	state, err := step.run(l)
	err = activity.CommandError(ctx, err)
	if err == nil && state.State == "blocked" {
		err = errors.New(state.Problem)
	}
	if err != nil {
		state = p.inspectLine(l, p.Progress.Lines[l.ID])
		if !activity.Canceled(err) && !errors.Is(err, errVRAM) && !errors.Is(err, errRAM) && ctx.Err() == nil {
			state.State, state.Problem = "blocked", err.Error()
			activity.Action(ctx, l.ID+" · "+err.Error())
		}
	}
	p.Progress.Lines[l.ID] = state
	p.summarize()
	return err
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

func improveGame(ctx context.Context, root, name string) error {
	if !engineFrom(ctx).curatedLoRA() {
		return errors.New("улучшение LoRA доступно для OmniVoice, Spero-1, Fish S2 Pro, VoxCPM2 и CosyVoice 3")
	}
	return withRAM(ctx, func(ctx context.Context) error {
		lock, err := openProfileLock(root)
		if err != nil {
			return err
		}
		defer lock.Close()
		p, err := readProfile(root, "lora")
		if err != nil {
			return err
		}
		p.inspectVoices()
		activity.Send(ctx, activity.Event{Game: filepath.Clean(root), Message: "Проверка LoRA персонажей"})
		return p.improveCosy(ctx, name)
	})
}

func (p *profile) prepareStageAdapters(ctx context.Context, stage string, speakers []string) error {
	if stage == "build" && p.engine.curatedLoRA() && p.focus == nil {
		if err := p.improveCosy(ctx, ""); err != nil {
			return err
		}
	}
	if p.needsAdapters(stage) {
		return p.prepareTakeAdapters(ctx, speakers...)
	}
	return nil
}
