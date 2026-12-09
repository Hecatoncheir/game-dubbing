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

const folderStage = "render-folder"

type dubFolder struct {
	children []string
	count    int
}

type dubFolders struct {
	dirs  map[string]*dubFolder
	files map[string]bool
}

// Дерево берём с диска, а голос и оригинал сопоставляем по полному ID в профиле.
func (p *profile) dubFolders() (*dubFolders, error) {
	tree := &dubFolders{dirs: map[string]*dubFolder{".": {}}, files: make(map[string]bool)}
	base, err := filepath.EvalSymlinks(p.file(p.Paths.DubText, ""))
	if os.IsNotExist(err) {
		return tree, nil
	}
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(p.Lines))
	for _, l := range p.Lines {
		known[l.ID] = true
	}
	err = fs.WalkDir(os.DirFS(base), ".", func(rel string, entry fs.DirEntry, err error) error {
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
		if !txt || !entry.Type().IsRegular() || !known[id] {
			return nil
		}
		tree.files[id] = true
		for {
			tree.dirs[parent].count++
			if parent == "." {
				break
			}
			parent = path.Dir(parent)
		}
		return nil
	})
	return tree, err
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

func renderFolders(ctx context.Context, root string, reuse bool, dirs ...string) error {
	if len(dirs) == 0 {
		return errors.New("не выбраны директории для озвучки")
	}
	return withRAM(ctx, func(ctx context.Context) error {
		p, lock, err := lockProfile(root, "render")
		if err != nil {
			return err
		}
		defer lock.Close()
		tree, err := p.dubFolders()
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			if f := tree.dirs[dir]; f == nil || f.count == 0 {
				return fmt.Errorf("в директории %s нет подготовленных TXT для реплик профиля", dir)
			}
		}
		selected := tree.lines(p, dirs...)
		activity.Send(ctx, activity.Event{Game: filepath.Clean(root), Message: "Переозвучка · " + strings.Join(dirs, ", ")})
		if p.Progress.Lines == nil {
			p.Progress.Lines = make(map[string]lineState)
		}
		if p.Progress.FolderRuns == nil {
			p.Progress.FolderRuns = make(map[string]map[string]string)
		}
		key := folderRunKey(dirs)
		if p.Progress.FolderRuns[key] == nil {
			p.Progress.FolderRuns[key] = make(map[string]string)
		}
		done := p.Progress.FolderRuns[key]
		err = resumeOnVRAM(ctx, func() int { return len(done) }, func(ctx context.Context) error {
			return p.renderFolderLines(ctx, selected, done, reuse)
		})
		if err == nil {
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
	sub, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		return old, "", err
	}
	original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		return old, "", err
	}
	if old.AccentText != accentSignature(text) {
		marked, err := tone.markForTake(ctx, p.spokenText(text))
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
	dir := p.file(p.Paths.Translate, "")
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
