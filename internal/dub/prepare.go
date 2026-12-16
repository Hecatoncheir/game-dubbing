package dub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/platform"
	"game-dubbing/internal/poe2"
	"game-dubbing/internal/steam"
	"go.yaml.in/yaml/v3"
)

const prepareLabel = "Подготовить к дубляжу игру"

type preparation struct {
	Version                   int
	AppID                     string `json:"app_id"`
	Profile, Format, Language string
	Address                   string `json:"address,omitempty"`
	Requires                  []string
	Characters                map[string]string
	Lines                     []prepareLine
	Banks                     []prepareBank
	Headers                   map[string][][]byte
	Helpers                   map[string]prepareHelper
	dir                       string
}
type prepareLine struct {
	MixChannels                  int `json:"mix_channels"`
	ID, Character, Audio, Target string
	SourceText                   string `json:"source_text"`
	RussianText                  string `json:"russian_text"`
	Slice                        *sourceSpan
	Frames                       int
	Parts                        []sourceSpan
	Subtitle                     *struct {
		Catalog, Key string
		Part         int
		EnglishHash  string `json:"en_sha256"`
	}
}
type sourceSpan struct {
	Wav                   string
	Start, Frames, Offset int
}
type prepareBank struct {
	File, SHA256 string
	Bytes        int64
	Quality      int
	Tracks       map[string]string
	Samples      map[string]string
	Timelines    map[string]struct {
		Original string
		Clips    []struct {
			Line        string
			Start       int  `json:"start_frame"`
			End         int  `json:"end_frame"`
			SourceStart *int `json:"source_start_frame"`
		}
	}
}
type preparableGame struct {
	steam.Game
	recipe *preparation
}
type prepareList struct {
	Games     []preparableGame
	Notes     []string
	Libraries []string
}

func recipeDirs() []string {
	if dir := os.Getenv("GAME_DUBBING_PREPARE_DIR"); dir != "" {
		return []string{dir}
	}
	dirs := []string{"prepare"}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(exe), "prepare"))
	}
	return dirs
}

func loadRecipe(file string) (*preparation, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 32<<20 {
		return nil, fmt.Errorf("ожидался JSON до 32 МиБ")
	}
	var r preparation
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err = d.Decode(&r); err != nil {
		return nil, err
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("ожидался один документ JSON")
	}
	id, err := strconv.ParseUint(r.AppID, 10, 32)
	if err != nil || id == 0 || r.Version != 1 || !localPath(r.Profile) || strings.Contains(r.Profile, "/") || strings.HasPrefix(r.Profile, ".") || len(r.Requires) == 0 {
		return nil, fmt.Errorf("нужны version: 1, app_id, имя профиля и requires")
	}
	for _, p := range r.Requires {
		if !localPath(p) {
			return nil, fmt.Errorf("недопустимый путь %q", p)
		}
	}
	switch r.Format {
	case poe2.Format:
		if r.AppID != "2694490" || !slices.Contains(r.Requires, poe2.IndexPath) || (r.Address != "" && r.Address != "male" && r.Address != "female") {
			return nil, fmt.Errorf("проверьте App ID, индекс Bundles2 и address (male или female)")
		}
	case "dispatch-fmod", "wav":
		if len(r.Lines) == 0 {
			return nil, fmt.Errorf("пустой список реплик")
		}
	case "external":
		if len(r.Helpers) == 0 {
			return nil, fmt.Errorf("не указаны helpers")
		}
	default:
		return nil, fmt.Errorf("неизвестный формат %q", r.Format)
	}
	r.dir = filepath.Dir(file)
	return &r, nil
}

func availablePreparations(ctx context.Context) (prepareList, error) {
	var list prepareList
	recipes := map[string]*preparation{}
	seen := map[string]bool{}
	for _, dir := range recipeDirs() {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return list, err
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		entries, err := os.ReadDir(abs)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return list, err
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !strings.EqualFold(filepath.Ext(e.Name()), ".json") {
				continue
			}
			file := filepath.Join(abs, e.Name())
			r, err := loadRecipe(file)
			if err != nil {
				list.Notes = append(list.Notes, file+": "+err.Error())
				continue
			}
			if recipes[r.AppID] == nil {
				recipes[r.AppID] = r
			}
		}
	}
	if len(recipes) == 0 {
		list.Notes = append(list.Notes, "Добавьте инструкцию игры в директорию prepare.")
	}
	games, libs, notes, err := steam.Discover(ctx)
	list.Libraries = libs
	list.Notes = append(list.Notes, notes...)
	for _, g := range games {
		r := recipes[g.ID]
		if r == nil {
			continue
		}
		if err := r.available(g.Dir); err != nil {
			list.Notes = append(list.Notes, g.Name+" · "+err.Error())
			continue
		}
		list.Games = append(list.Games, preparableGame{g, r})
	}
	return list, err
}

func (r *preparation) available(root string) error {
	required := slices.Clone(r.Requires)
	if r.Format == "wav" {
		for _, l := range r.Lines {
			required = append(required, l.Audio)
			if l.SourceText != "" {
				required = append(required, l.SourceText)
			}
			if l.RussianText != "" {
				required = append(required, l.RussianText)
			}
		}
	}
	for _, rel := range required {
		if _, err := requiredFile(root, rel); err != nil {
			return err
		}
	}
	for _, b := range r.Banks {
		info, err := requiredFile(root, b.File)
		if err != nil {
			return err
		}
		if len(b.SHA256) != 64 || strings.Trim(b.SHA256, "0123456789abcdef") != "" {
			return fmt.Errorf("неверная SHA-256 банка %s", b.File)
		}
		if info.Size() != b.Bytes {
			cache, e := bankCachePath(b.SHA256)
			if e == nil {
				if saved, e := os.Stat(cache); e == nil && saved.Mode().IsRegular() && saved.Size() == b.Bytes {
					continue
				}
			}
			return fmt.Errorf("%s · требуется исходный банк подходящей версии", b.File)
		}
	}
	if r.Format == poe2.Format {
		_, err := poe2.Module()
		return err
	}
	if r.Format == "external" {
		_, _, err := r.helperSource()
		return err
	}
	return nil
}
func requiredFile(root, rel string) (os.FileInfo, error) {
	name, err := steamChild(root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s · ожидался обычный файл", rel)
	}
	return info, nil
}
func (g preparableGame) prepare(ctx context.Context, games string) error {
	r := g.recipe
	if err := os.MkdirAll(games, 0755); err != nil {
		return err
	}
	dest := filepath.Join(games, r.Profile)
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("профиль %s уже существует. Выберите его в меню игр", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	temp, err := os.MkdirTemp(games, steamStaging)
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	root, err := filepath.Abs(temp)
	if err != nil {
		return err
	}
	if err = r.available(g.Dir); err != nil {
		return err
	}
	if r.Format == "external" {
		helper, err := r.fetchHelper(ctx)
		if err != nil {
			return err
		}
		hash, err := fileDigest(helper)
		if err != nil {
			return err
		}
		if hash != r.Helpers[runtime.GOOS+"-"+runtime.GOARCH].SHA256 {
			return fmt.Errorf("не совпала SHA-256 обработчика %s", helper)
		}
		cmd := exec.CommandContext(ctx, helper, "--game-dir", g.Dir, "--output", root)
		platform.CommandGroup(cmd, false)
		cmd.Stdout = activity.Stderr(ctx)
		cmd.Stderr = cmd.Stdout
		if err = cmd.Run(); err != nil {
			return err
		}
	} else if r.Format == poe2.Format {
		if err = g.preparePoE2(ctx, root); err != nil {
			return err
		}
	} else if err = g.buildProfile(ctx, root); err != nil {
		return err
	}
	p, err := readProfile(root, "build")
	if err != nil {
		return err
	}
	if err = checkPreparedFiles(ctx, p); err != nil {
		return err
	}
	if err = nextUnit(ctx); err != nil {
		return err
	}
	guard, err := openProfileLock(games)
	if err != nil {
		return err
	}
	defer guard.Close()
	if _, err = os.Lstat(dest); err == nil {
		return fmt.Errorf("%s уже существует", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(root, dest)
}

func checkPreparedFiles(ctx context.Context, p *profile) error {
	for _, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := requiredFile(p.root, p.Paths.Original+"/"+l.ID+".wav"); err != nil {
			return err
		}
	}
	for _, c := range p.Characters {
		if _, err := requiredFile(p.root, p.Paths.Original+"/"+c.Reference); err != nil {
			return err
		}
	}
	for _, f := range p.Package.Files {
		for _, t := range f.Timelines {
			if _, err := requiredFile(p.root, p.Paths.Original+"/"+t.Original); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g preparableGame) buildProfile(ctx context.Context, root string) error {
	r := g.recipe
	p := newProfile(root)
	p.Version = 1
	p.Game = r.Profile
	p.SteamDir = g.Dir
	if r.Language != "" {
		p.SourceLanguage = r.Language
	}
	p.Package.Archive = r.Profile + ".zip"
	if len(r.Characters) > 0 {
		p.Characters = map[string]character{}
		for k, ref := range r.Characters {
			p.Characters[k] = character{Reference: ref}
		}
	}
	for _, l := range r.Lines {
		p.Lines = append(p.Lines, lineSpec{ID: l.ID, Character: l.Character})
		if r.Format == "wav" {
			target := l.Target
			if target == "" {
				target = l.Audio
			}
			p.Package.Files = append(p.Package.Files, packedFile{Target: target, Format: "wav", Line: l.ID})
		}
	}
	for _, b := range r.Banks {
		timelines := map[string]timelineSpec{}
		for k, t := range b.Timelines {
			ts := timelineSpec{Original: t.Original}
			for _, c := range t.Clips {
				ts.Clips = append(ts.Clips, timelineClip{c.Line, c.Start, c.End, c.SourceStart})
			}
			timelines[k] = ts
		}
		p.Package.Files = append(p.Package.Files, packedFile{Target: b.File, SourceHash: b.SHA256, Quality: b.Quality, Samples: b.Samples, Timelines: timelines, Format: "fmod-fsb5-vorbis"})
	}
	p.characterDefaults()
	if err := p.validate("build"); err != nil {
		return err
	}
	for _, dir := range p.Paths.dirs() {
		if err := os.MkdirAll(p.file(dir, ""), 0755); err != nil {
			return err
		}
	}
	if r.Format == "wav" {
		for i, l := range r.Lines {
			if err := nextUnit(ctx); err != nil {
				return err
			}
			activity.Step(ctx, prepareLabel, i, len(r.Lines), l.ID)
			if err := g.copyLooseLine(p, l); err != nil {
				return err
			}
		}
	} else if err := g.prepareDispatch(ctx, p); err != nil {
		return err
	}
	raw, err := yaml.Marshal(&p.spec)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(root, "spec.yaml"), raw)
}
func (g preparableGame) copyLooseLine(p *profile, l prepareLine) error {
	for _, pair := range []struct{ src, dir, ext string }{{l.Audio, p.Paths.Original, ".wav"}, {l.SourceText, p.Paths.OriginalText, ".txt"}, {l.RussianText, p.Paths.TranslateText, ".txt"}} {
		if pair.src == "" && pair.ext == ".txt" {
			continue
		}
		src, err := steamChild(g.Dir, pair.src)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if pair.ext == ".wav" {
			if _, err = readPCM16(data); err != nil {
				return fmt.Errorf("%s: %w", src, err)
			}
		}
		if err = atomicWrite(p.file(pair.dir, l.ID+pair.ext), data); err != nil {
			return err
		}
	}
	return nil
}

func prepareCommand(ctx context.Context, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("запуск: game-dubbing prepare [APPID]")
	}
	l, err := availablePreparations(ctx)
	if err != nil {
		return err
	}
	for _, msg := range l.Notes {
		fmt.Fprintln(os.Stderr, msg)
	}
	if len(args) == 0 {
		for _, lib := range l.Libraries {
			fmt.Println("Библиотека Steam ·", lib)
		}
		for _, g := range l.Games {
			fmt.Printf("%s  %s  %s\n", g.ID, g.Name, g.Dir)
		}
		if len(l.Games) == 0 {
			fmt.Println("Поддерживаемые установленные игры не найдены.")
		}
		return nil
	}
	i := slices.IndexFunc(l.Games, func(g preparableGame) bool { return g.ID == args[0] })
	if i < 0 {
		return fmt.Errorf("в библиотеках Steam нет подходящей игры %s", args[0])
	}
	if err = l.Games[i].prepare(ctx, "Games"); err == nil {
		fmt.Println("Готов профиль", filepath.Join("Games", l.Games[i].recipe.Profile))
	}
	return err
}
