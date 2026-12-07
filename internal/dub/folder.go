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

func (t *dubFolders) lines(p *profile, dir string) []lineSpec {
	var selected []lineSpec
	for _, l := range p.Lines {
		if t.files[l.ID] && (dir == "." || strings.HasPrefix(l.ID, dir+"/")) {
			selected = append(selected, l)
		}
	}
	return selected
}

func renderFolder(ctx context.Context, root, dir string) error {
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
		if f := tree.dirs[dir]; f == nil || f.count == 0 {
			return fmt.Errorf("в папке %s нет подготовленных TXT для реплик профиля", dir)
		}
		selected := tree.lines(p, dir)
		activity.Send(ctx, activity.Event{Game: filepath.Clean(root), Message: "Переозвучка папки · " + dir})
		if p.Progress.Lines == nil {
			p.Progress.Lines = make(map[string]lineState)
		}
		if p.Progress.FolderRuns == nil {
			p.Progress.FolderRuns = make(map[string]map[string]string)
		}
		if p.Progress.FolderRuns[dir] == nil {
			p.Progress.FolderRuns[dir] = make(map[string]string)
		}
		done := p.Progress.FolderRuns[dir]
		err = resumeOnVRAM(ctx, func() int { return len(done) }, func(ctx context.Context) error {
			return p.renderFolderLines(ctx, selected, done)
		})
		if err == nil {
			delete(p.Progress.FolderRuns, dir)
		}
		if activity.Canceled(nextUnit(ctx)) {
			activity.Action(ctx, savingOnExit)
		}
		return errors.Join(err, p.save())
	})
}

func (p *profile) renderFolderLines(ctx context.Context, lines []lineSpec, completed map[string]string) error {
	defer p.closeCosy()
	p.voices = make(map[string]characterFiles)
	if p.Progress.Characters == nil {
		p.Progress.Characters = make(map[string]string)
	}
	pending := make([]lineSpec, 0, len(lines))
	speakers := make(map[string]bool)
	for _, l := range lines {
		if err := nextUnit(ctx); err != nil {
			return err
		}
		if _, ok := p.voices[l.Character]; !ok {
			p.inspectVoice(l.Character)
		}
		if key, ok := completed[l.ID]; ok {
			s := p.inspectLine(l, p.Progress.Lines[l.ID])
			if s.State == "ready" && !s.UseOriginal && key == folderTakeKey(ctx, s) {
				continue
			}
			delete(completed, l.ID)
		}
		pending = append(pending, l)
		speakers[l.Character] = true
	}
	done := len(lines) - len(pending)
	activity.Step(ctx, audioStage, done, len(lines), "")
	if len(pending) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(speakers))
	if err := p.prepareFolderVoices(ctx, names); err != nil {
		return err
	}
	if err := p.prepareTakeAdapters(ctx, names...); err != nil {
		return err
	}

	var accent recorder
	defer accent.close()
	tone := recorder{mode: conversionOnly}
	defer tone.close()
	var failures []error
	for _, l := range pending {
		if err := nextUnit(ctx); err != nil {
			return errors.Join(append(failures, err)...)
		}
		activity.Step(ctx, audioStage, done, len(lines), l.Character+" · "+l.ID)
		s, err := p.renderFolderTake(ctx, l, &accent, &tone)
		if err = activity.CommandError(ctx, err); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", l.ID, err))
			if ctx.Err() != nil || errors.Is(err, models.ErrDeviceUnavailable) || errors.Is(err, errRAM) {
				break
			}
			activity.Action(ctx, l.ID+" · "+err.Error())
			continue
		}
		completed[l.ID] = folderTakeKey(ctx, s)
		p.Progress.Lines[l.ID] = s
		p.Progress.Archive = "pending"
		p.summarize()
		if err := p.save(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		done++
		activity.Step(ctx, audioStage, done, len(lines), "")
	}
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

func (p *profile) renderFolderTake(ctx context.Context, l lineSpec, accent, tone *recorder) (lineState, error) {
	old := p.Progress.Lines[l.ID]
	if err := p.checkOutputFolder(l.ID); err != nil {
		return old, err
	}
	txt := p.file(p.Paths.DubText, l.ID+".txt")
	text, err := readTextFile(txt)
	if err != nil {
		return old, err
	}
	if text == "" {
		return old, errors.New("пустой текст для озвучки")
	}
	sub, err := readTextFile(p.file(p.Paths.TranslateText, l.ID+".txt"))
	if err != nil && !os.IsNotExist(err) {
		return old, err
	}
	original, err := fileDigest(p.file(p.Paths.Original, l.ID+".wav"))
	if err != nil {
		return old, err
	}
	if old.AccentText != accentSignature(text) {
		tone.close()
		if err := accent.ensureAccents(ctx); err != nil {
			return old, err
		}
		marked, err := accent.frontend.markStress(ctx, p.spokenText(text), accent.chooseStress)
		if err != nil {
			return old, err
		}
		if marked != text {
			if err := atomicWrite(txt, []byte(marked+"\n")); err != nil {
				return old, err
			}
		}
		old.AccentText = accentSignature(marked)
	}
	// Снимаем выбор оригинала только в состоянии, которое будет записано после успешного дубля.
	old.UseOriginal = false
	old.AdaptSource = p.adaptationKey(l, sub, original)
	// Озвучка при необходимости загрузит разметчик для короткого варианта.
	accent.close()
	if engineFrom(ctx) == sileroTTS {
		tone.releaseGrowingSessions(ctx)
	}
	return p.renderPreparedLine(ctx, l, old, tone)
}

// Вложенная ссылка в translate могла бы перенаправить запись в соседнюю папку.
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
			return fmt.Errorf("папка вывода %s указывает на символическую ссылку", dir)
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
