package dub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/models"
)

const (
	folderStage      = "render-folder"
	redubFolderStage = "redub-folder"
)

type folderScope int

const (
	allPrepared folderScope = iota
	missingWAV
)

type dubFolder struct {
	children []string
	count    int
	progress folderProgress
}

type folderProgress struct {
	total, translated, wav int
}

func (s *folderProgress) add(other folderProgress) {
	s.total += other.total
	s.translated += other.translated
	s.wav += other.wav
}

func (s folderProgress) label() string {
	if s.total == 0 {
		return "нет реплик"
	}
	return fmt.Sprintf("переведено %d%% · готово WAV %d%%", 100*s.translated/s.total, 100*s.wav/s.total)
}

func (p *profile) folderLineProgress(id string, hasPreparedText bool) folderProgress {
	row := folderProgress{total: 1}
	translated := p.Progress.Lines[id].Translated
	if !translated && hasPreparedText {
		// Вручную подготовленный текст иногда бывает единственным русским текстом реплики.
		prepared, _ := readTextFile(p.file(p.Paths.DubText, id+".txt"))
		translated = prepared != ""
	}
	if translated {
		row.translated = 1
	}
	if archiveWAVCandidate(p.file(p.Paths.Translate, id+".wav")) {
		row.wav = 1
	}
	return row
}

type dubFolders struct {
	dirs  map[string]*dubFolder
	files map[string]bool
	scope folderScope
}

// Дерево берём с диска, а голос и оригинал сопоставляем по полному ID в профиле.
func (p *profile) dubFolders(scope folderScope) (*dubFolders, error) {
	tree := &dubFolders{dirs: map[string]*dubFolder{".": {}}, files: make(map[string]bool), scope: scope}
	err := fs.WalkDir(os.DirFS(p.file(p.Paths.DubText, "")), ".", func(rel string, entry fs.DirEntry, err error) error {
		if rel == "." && os.IsNotExist(err) {
			return nil
		}
		if err != nil || rel == "." {
			return err
		}
		parent := path.Dir(rel)
		if entry.IsDir() {
			tree.dirs[rel] = &dubFolder{}
			tree.dirs[parent].children = append(tree.dirs[parent].children, rel)
			return nil
		}
		id, txt := strings.CutSuffix(rel, ".txt")
		if txt && entry.Type().IsRegular() {
			tree.files[id] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, l := range p.Lines {
		row := p.folderLineProgress(l.ID, tree.files[l.ID])
		if scope == missingWAV && row.wav != 0 {
			delete(tree.files, l.ID)
		}
		for dir := path.Dir(l.ID); ; dir = path.Dir(dir) {
			if node := tree.dirs[dir]; node != nil {
				node.progress.add(row)
				if tree.files[l.ID] {
					node.count++
				}
			}
			if dir == "." {
				break
			}
		}
	}
	return tree, nil
}

// Директории в очереди не пересекаются. Внутри каждой сохраняем порядок реплик профиля.
func (t *dubFolders) lines(p *profile, dirs ...string) []lineSpec {
	var selected []lineSpec
	for _, dir := range dirs {
		for _, l := range p.Lines {
			if t.files[l.ID] && (dir == "." || strings.HasPrefix(l.ID, dir+"/")) {
				selected = append(selected, l)
			}
		}
	}
	return selected
}

func folderRunKey(dirs []string) string {
	// В путях из WalkDir нет двойного разделителя. Для одной директории остаётся прежний ключ.
	return strings.Join(dirs, "//")
}

func renderFolders(ctx context.Context, root string, scope folderScope, reuse bool, dirs ...string) error {
	if len(dirs) == 0 {
		return errors.New("не выбраны директории для озвучки")
	}
	return withRAM(ctx, func(ctx context.Context) error {
		p, lock, err := lockProfile(root, "render")
		if err != nil {
			return err
		}
		defer lock.Close()
		tree, err := p.dubFolders(scope)
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			if f := tree.dirs[dir]; f == nil || scope == allPrepared && f.count == 0 {
				return fmt.Errorf("в директории %s нет подготовленных TXT для реплик профиля", dir)
			}
		}
		selected := tree.lines(p, dirs...)
		if len(selected) == 0 {
			activity.Action(ctx, "Нет реплик для выбранной операции")
			return nil
		}
		activity.Send(ctx, activity.Event{Game: filepath.Clean(root), Message: "Озвучка · " + strings.Join(dirs, ", ")})
		if p.Progress.Lines == nil {
			p.Progress.Lines = make(map[string]lineState)
		}
		// В обычной озвучке каждый записанный WAV сам служит контрольной точкой.
		key := folderRunKey(dirs)
		done := make(map[string]string)
		if scope == allPrepared {
			if p.Progress.FolderRuns == nil {
				p.Progress.FolderRuns = make(map[string]map[string]string)
			}
			if p.Progress.FolderRuns[key] == nil {
				p.Progress.FolderRuns[key] = done
			}
			done = p.Progress.FolderRuns[key]
		}
		err = resumeOnVRAM(ctx, func() int { return len(done) }, func(ctx context.Context) error {
			return p.renderFolderLines(ctx, selected, done, reuse)
		})
		if err == nil && scope == allPrepared {
			delete(p.Progress.FolderRuns, key)
		}
		if activity.Canceled(nextUnit(ctx)) {
			activity.Action(ctx, savingOnExit)
		}
		return errors.Join(err, p.save())
	})
}

func (p *profile) pendingFolderLines(ctx context.Context, lines []lineSpec, completed map[string]string, reuse bool) ([]lineSpec, []string, error) {
	p.voices = make(map[string]characterFiles)
	if p.Progress.Characters == nil {
		p.Progress.Characters = make(map[string]string)
	}
	pending := make([]lineSpec, 0, len(lines))
	speakers := make(map[string]bool)
	for _, l := range lines {
		if err := nextUnit(ctx); err != nil {
			return nil, nil, err
		}
		if _, ok := p.voices[l.Character]; !ok {
			p.inspectVoice(l.Character)
		}
		if key, ok := completed[l.ID]; ok {
			s := p.inspectLine(l, p.Progress.Lines[l.ID])
			expected := folderTakeKey(ctx, s)
			if s.State == "ready" && !s.UseOriginal && (key == expected || reuse && key == "reuse:"+expected) {
				continue
			}
			delete(completed, l.ID)
		}
		pending = append(pending, l)
		speakers[l.Character] = true
	}
	return pending, slices.Sorted(maps.Keys(speakers)), nil
}

func (p *profile) renderFolderLines(ctx context.Context, lines []lineSpec, completed map[string]string, reuse bool) error {
	defer p.closeCosy()
	pending, names, err := p.pendingFolderLines(ctx, lines, completed, reuse)
	if err != nil {
		return err
	}
	done := len(lines) - len(pending)
	activity.Step(ctx, audioStage, done, len(lines), "")
	if len(pending) == 0 {
		return nil
	}
	if err := p.prepareFolderVoices(ctx, names); err != nil {
		return err
	}
	var takes folderTakes
	if reuse {
		activity.Action(ctx, "Поиск готовых дублей во всех директориях игры")
		takes, err = p.indexFolderTakes(ctx)
		if err != nil {
			return err
		}
	}

	tone := recorder{}
	defer tone.close()
	var failures []error
	copied, kept, recorded := 0, 0, 0
	adaptersReady := false
	for _, l := range pending {
		if err := nextUnit(ctx); err != nil {
			return errors.Join(append(failures, err)...)
		}
		activity.Step(ctx, audioStage, done, len(lines), l.Character+" · "+l.ID)
		s, source, err := p.prepareFolderTake(ctx, l, &tone, takes)
		if err == nil && source == "" {
			if !adaptersReady {
				if err := p.prepareTakeAdapters(ctx, names...); err != nil {
					return errors.Join(append(failures, err)...)
				}
				adaptersReady = true
				activity.Step(ctx, audioStage, done, len(lines), l.Character+" · "+l.ID)
			}
			if engineFrom(ctx) == sileroTTS {
				tone.releaseGrowingSessions(ctx)
			}
			s, err = p.renderPreparedLine(ctx, l, s, &tone)
		}
		if err = activity.CommandError(ctx, err); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", l.ID, err))
			if ctx.Err() != nil || errors.Is(err, models.ErrDeviceUnavailable) || errors.Is(err, errRAM) {
				break
			}
			activity.Action(ctx, l.ID+" · "+err.Error())
			continue
		}
		key := folderTakeKey(ctx, s)
		if source != "" {
			key = "reuse:" + key
		}
		switch source {
		case "":
			recorded++
		case l.ID:
			kept++
		default:
			copied++
		}
		completed[l.ID] = key
		p.Progress.Lines[l.ID] = s
		if reuse {
			takes.add(p, l)
		}
		p.Progress.Archive = "pending"
		p.summarize()
		if err := p.save(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		done++
		activity.Saved(ctx, audioStage, l.ID, nil)
		activity.Step(ctx, audioStage, done, len(lines), "")
	}
	activity.Printf(ctx, "За этот запуск · синтезировано %d · скопировано %d · сохранено прежних %d\n", recorded, copied, kept)
	return errors.Join(failures...)
}

func (p *profile) prepareFolderVoices(ctx context.Context, names []string) error {
	if engineFrom(ctx).presetVoice() {
		return ctx.Err()
	}
	var r recorder
	defer r.close()
	for i, name := range names {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		activity.Step(ctx, voiceStage, i, len(names), name)
		if p.voices[name].vector == nil {
			r.releaseGrowingSessions(ctx)
			if err := p.prepareCharacter(ctx, name, &r); err != nil {
				return fmt.Errorf("голос %s: %w", name, err)
			}
			p.inspectVoice(name)
			if p.voices[name].vector == nil {
				return fmt.Errorf("не удалось подтвердить отпечаток %s", name)
			}
		}
	}
	activity.Step(ctx, voiceStage, len(names), len(names), "")
	return nil
}

// Прогноз и озвучка директории ищут подходящие WAV по одной формулировке.
func (p *profile) folderWording(l lineSpec, prepared string) (text, subtitle string, err error) {
	subtitle, err = optionalText(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil {
		return "", "", err
	}
	if addedDubEcho(subtitle, prepared) {
		text, err = subtitleWords(subtitle)
		return text, subtitle, err
	}
	return prepared, subtitle, nil
}

// Возвращает ID использованного дубля или подготовленное состояние для синтеза.
func (p *profile) prepareFolderTake(ctx context.Context, l lineSpec, tone *recorder, takes folderTakes) (lineState, string, error) {
	old := p.Progress.Lines[l.ID]
	if err := p.checkOutputFolder(l.ID); err != nil {
		return old, "", err
	}
	txt := p.file(p.Paths.DubText, l.ID+".txt")
	text, err := readTextFile(txt)
	if err != nil {
		return old, "", err
	}
	if text == "" {
		return old, "", errors.New("пустой текст для озвучки")
	}
	spoken, sub, err := p.folderWording(l, text)
	if err != nil {
		return old, "", err
	}
	original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		return old, "", err
	}
	if spoken != text {
		activity.Printf(ctx, "%s · %s. Восстанавливаю исходный субтитр.\n", l.ID, echoProblem)
	}
	if spoken != text || old.AccentText != accentSignature(text) {
		marked, err := tone.markForTake(ctx, p.spokenText(spoken))
		if err != nil {
			return old, "", err
		}
		if marked != text {
			if err := atomicWrite(txt, []byte(marked+"\n")); err != nil {
				return old, "", err
			}
		}
		text = marked
		old.AccentText = accentSignature(text)
	}
	// Снимаем выбор оригинала только в состоянии, которое будет записано после успешного дубля.
	old.UseOriginal = false
	old.AdaptSource = p.adaptationKey(l, sub, original)
	take, err := takes.newest(ctx, p, l, text)
	if err != nil {
		return old, "", err
	}
	if take != nil {
		s, err := p.useFolderTake(ctx, l, old, text, take)
		return s, take.id, err
	}
	return old, "", nil
}

// Вложенная ссылка в translate могла бы перенаправить запись в соседнюю директорию.
func (p *profile) checkOutputFolder(id string) error {
	return p.checkLineDirectory(p.Paths.Translate, id)
}

func (p *profile) checkLineDirectory(base, id string) error {
	dir := p.file(base, "")
	for _, part := range strings.Split(path.Dir(id), "/") {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("директория вывода %s указывает на символическую ссылку", dir)
		}
	}
	return nil
}

func folderTakeKey(ctx context.Context, s lineState) string {
	if engineFrom(ctx) == qwenTTS {
		return signature(s.Input, s.Audio)
	}
	return signature(engineFrom(ctx).String(), s.Input, s.Audio)
}
