package dub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"game-dubbing/internal/dispatch"
	"game-dubbing/internal/steam"
	"go.yaml.in/yaml/v3"
)

const steamCatalog = "steam-lines.json"
const steamStaging = ".steam-import-"

func profileDirectory(entry os.DirEntry) bool {
	return entry.IsDir() && !strings.HasPrefix(entry.Name(), steamStaging)
}

type steamSource struct {
	Path      string `json:"path" jsonschema:"Относительный путь к WAV или папке с репликами только этого персонажа"`
	Character string `json:"character" jsonschema:"Постоянный идентификатор персонажа во всех эпизодах"`
}

type steamImportArg struct {
	AppID          string        `json:"app_id"`
	Sources        []steamSource `json:"sources" jsonschema:"Файлы или папки выбранного эпизода и их персонажи"`
	SourceLanguage string        `json:"source_language,omitempty" jsonschema:"Язык оригинала для нового профиля, по умолчанию en"`
	Apply          bool          `json:"apply,omitempty" jsonschema:"Записать исходники и профиль; по умолчанию только проверить"`
}

type steamLine struct {
	Path      string `json:"path"`
	Character string `json:"character"`
	Hash      string `json:"sha256"`
	Source    string `json:"source,omitempty"`
	Russian   string `json:"ru,omitempty"`
}

func (l steamLine) id() string { return strings.TrimSuffix(l.Path, filepath.Ext(l.Path)) }

func readSteamLines(root string) ([]steamLine, error) {
	path, err := steamChild(root, steamCatalog)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []steamLine
	err = json.Unmarshal(data, &rows)
	return rows, err
}

func addSteamLines(p *profile, rows []steamLine) {
	p.references = dispatch.References{}
	for _, row := range rows {
		id := row.id()
		p.Lines = append(p.Lines, lineSpec{ID: id, Character: row.Character})
		p.Package.Files = append(p.Package.Files, packedFile{Format: "wav", Line: id, Target: row.Path})
		if row.Russian != "" && row.Source != "" {
			p.references[id] = dispatch.Reference{Original: row.Source, Russian: row.Russian}
		}
	}
}

func steamText(root, rel string) (string, error) {
	path, err := steamChild(root, rel)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return "", fmt.Errorf("ожидался текст одной реплики в %s", path)
	}
	s, err := readTextFile(path)
	s = strings.TrimSpace(strings.TrimPrefix(s, "\uFEFF"))
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("нужен субтитр в UTF-8: %s", rel)
	}
	return s, err
}

func steamWAV(root, rel string) ([]byte, error) {
	path, err := steamChild(root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return nil, fmt.Errorf("%s: ожидается отдельная реплика до 64 МиБ", rel)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if _, err := readPCM16(raw); err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	return raw, nil
}

func scanSteamSources(ctx context.Context, g steam.Game, in steamImportArg) ([]steamLine, error) {
	var rows []steamLine
	seen := map[string]string{}
	for _, src := range in.Sources {
		if !localPath(src.Character) || filepath.Base(src.Character) != src.Character || !localPath(src.Path) {
			return nil, errors.New("укажите относительный путь к репликам и имя одного персонажа")
		}
		found := false
		err := walkSteam(ctx, g.Dir, src.Path, func(name string) error {
			if !strings.EqualFold(filepath.Ext(name), ".wav") {
				return nil
			}
			found = true
			if previous := seen[name]; previous != "" {
				if previous != src.Character {
					return fmt.Errorf("%s назначен сразу двум персонажам", name)
				}
				return nil
			}
			raw, err := steamWAV(g.Dir, name)
			if err != nil {
				return err
			}
			row := steamLine{Path: name, Character: src.Character, Hash: textDigest(raw)}
			row.Source, err = steamText(g.Dir, row.id()+"."+in.SourceLanguage+".txt")
			if err != nil {
				return err
			}
			row.Russian, err = steamText(g.Dir, row.id()+".ru.txt")
			if err != nil {
				return err
			}
			rows = append(rows, row)
			seen[name] = src.Character
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("в %s нет отдельных WAV. Для банков и архивов нужен обработчик игры", src.Path)
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("укажите в sources хотя бы одну папку или файл с репликами")
	}
	return rows, nil
}

func mergeSteamLines(old, incoming []steamLine) ([]steamLine, error) {
	positions := map[string]int{}
	for i, row := range old {
		positions[row.Path] = i
	}
	for _, row := range incoming {
		pos, ok := positions[row.Path]
		if !ok {
			old = append(old, row)
			continue
		}
		prev := old[pos]
		if prev.Hash != row.Hash || prev.Character != row.Character || prev.Source != "" && row.Source != "" && prev.Source != row.Source || prev.Russian != "" && row.Russian != "" && prev.Russian != row.Russian {
			return nil, fmt.Errorf("изменились оригинал, персонаж или субтитр %s; проверьте %s", row.Path, steamCatalog)
		}
		if row.Source != "" {
			old[pos].Source = row.Source
		}
		if row.Russian != "" {
			old[pos].Russian = row.Russian
		}
	}
	return old, nil
}

func materializeSteamFile(root, rel, hash string, write bool, load func() ([]byte, error)) error {
	path, err := steamChild(root, rel)
	if err != nil {
		return err
	}
	existing, err := fileDigest(path)
	if err == nil {
		if existing != hash {
			return fmt.Errorf("в профиле уже есть другой файл %s", rel)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if !write {
		return nil
	}
	data, err := load()
	if err != nil {
		return err
	}
	if textDigest(data) != hash {
		return fmt.Errorf("во время импорта изменился %s", rel)
	}
	return atomicWrite(path, data)
}

func checkSteamSources(ctx context.Context, g steam.Game, p *profile, rows []steamLine, write bool) error {
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := materializeSteamFile(p.root, filepath.Join(p.Paths.Original, row.id()+".wav"), row.Hash, write, func() ([]byte, error) { return steamWAV(g.Dir, row.Path) })
		if err != nil {
			return err
		}
		if row.Source != "" {
			content := []byte(row.Source + "\n")
			err = materializeSteamFile(p.root, filepath.Join(p.Paths.OriginalText, row.id()+".txt"), textDigest(content), write, func() ([]byte, error) { return content, nil })
			if err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

var steamLanguage = regexp.MustCompile(`^[a-z]{2,3}$`)

func (a dubbingMCP) prepareSteam(ctx context.Context, in steamImportArg) (object, error) {
	g, err := steamGame(ctx, in.AppID)
	if err != nil {
		return nil, err
	}
	root, err := steamChild(a.games, "Steam-"+g.ID)
	if err != nil {
		return nil, err
	}
	lock, err := openProfileLock(root)
	if os.IsNotExist(err) {
		p := newProfile(root)
		p.Version, p.Game, p.SteamAppID, p.SteamDir = 1, g.Name, g.ID, g.Dir
		p.Package.Archive = "russian-dub.zip"
		if in.SourceLanguage != "" {
			p.SourceLanguage = in.SourceLanguage
		}
		return importSteamEpisode(ctx, g, in, p, nil, true)
	}
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	prior, err := readSteamLines(root)
	if err != nil {
		return nil, err
	}
	p, err := readSteamProfile(root, "status", prior)
	if err != nil {
		return nil, err
	}
	if p.SteamAppID != g.ID || in.SourceLanguage != "" && in.SourceLanguage != p.SourceLanguage {
		return nil, errors.New("игра или язык не совпадает с существующим профилем")
	}
	return importSteamEpisode(ctx, g, in, p, prior, false)
}

func importSteamEpisode(ctx context.Context, g steam.Game, in steamImportArg, p *profile, prior []steamLine, fresh bool) (object, error) {
	root := p.root
	in.SourceLanguage = p.SourceLanguage
	if !steamLanguage.MatchString(in.SourceLanguage) {
		return nil, errors.New("укажите код языка оригинала, например en")
	}
	found, err := scanSteamSources(ctx, g, in)
	if err != nil {
		return nil, err
	}
	rows, err := mergeSteamLines(prior, found)
	if err != nil {
		return nil, err
	}
	if fresh {
		addSteamLines(p, rows)
		p.characterDefaults()
		err = p.validate("build")
	} else {
		p, err = readSteamProfile(root, "build", rows)
	}
	if err != nil {
		return nil, err
	}
	official := 0
	for _, r := range found {
		if r.Source != "" && r.Russian != "" {
			official++
		}
	}
	result := object{"game": filepath.Base(root), "selected": len(found), "added": len(rows) - len(prior), "total": len(rows), "paired_subtitles": official, "applied": in.Apply}
	if !fresh {
		if err := checkSteamSources(ctx, g, p, found, false); err != nil {
			return nil, err
		}
	}
	if !in.Apply {
		return result, nil
	}
	if err := publishSteamEpisode(ctx, g, p, found, rows, fresh); err != nil {
		return nil, err
	}
	return result, nil
}

func publishSteamEpisode(ctx context.Context, g steam.Game, p *profile, found, rows []steamLine, fresh bool) error {
	root := p.root
	if fresh {
		tmp, err := os.MkdirTemp(filepath.Dir(root), steamStaging)
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		p.root = tmp
		specData, err := yaml.Marshal(map[string]any{
			"version": 1, "game": p.Game, "steam_appid": g.ID, "steam_dir": g.Dir,
			"source_language": p.SourceLanguage, "package": map[string]string{"archive": p.Package.Archive},
		})
		if err != nil {
			return err
		}
		if err = atomicWrite(filepath.Join(tmp, "spec.yaml"), specData); err != nil {
			return err
		}
	}
	if err := checkSteamSources(ctx, g, p, found, true); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	catalog := filepath.Join(p.root, steamCatalog)
	old, err := os.ReadFile(catalog)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !bytes.Equal(old, data) {
		if err := atomicWrite(catalog, data); err != nil {
			return err
		}
	}
	if fresh {
		// Только полностью подготовленный профиль становится доступен для озвучки.
		if err := unix.Renameat2(unix.AT_FDCWD, p.root, unix.AT_FDCWD, root, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
	}
	return nil
}
