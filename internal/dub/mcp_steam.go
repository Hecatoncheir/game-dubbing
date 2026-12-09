package dub

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"game-dubbing/internal/steam"
)

type steamArg struct {
	AppID string `json:"app_id" jsonschema:"ID установленной игры из list_steam_games"`
	Path  string `json:"path,omitempty" jsonschema:"Файл или директория относительно корня игры. По умолчанию осматривается вся игра."`
}

func steamGames(ctx context.Context, _ struct{}) (object, error) {
	games, warnings, err := steam.Games(ctx)
	return object{"games": games, "warnings": warnings}, err
}

func steamGame(ctx context.Context, id string) (steam.Game, error) {
	games, warnings, err := steam.Games(ctx)
	if err != nil {
		return steam.Game{}, err
	}
	for _, g := range games {
		if g.ID == id {
			return g, nil
		}
	}
	return steam.Game{}, fmt.Errorf("игра %q отсутствует в доступных библиотеках Steam. Проверьте list_steam_games (предупреждений: %d)", id, len(warnings))
}

// При импорте разрешены только обычные файлы внутри выбранного каталога.
func steamChild(root, rel string) (string, error) {
	if !localPath(rel) {
		return "", fmt.Errorf("недопустимый относительный путь %q", rel)
	}
	full := root
	for _, part := range strings.Split(rel, "/") {
		full = filepath.Join(full, part)
		info, err := os.Lstat(full)
		if os.IsNotExist(err) {
			return filepath.Join(root, rel), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() && !info.Mode().IsRegular() {
			return "", fmt.Errorf("ожидался обычный файл или каталог: %s", full)
		}
	}
	return full, nil
}

func walkSteam(ctx context.Context, root, rel string, visit func(string) error) error {
	start := root
	if rel != "" {
		var err error
		start, err = steamChild(root, rel)
		if err != nil {
			return err
		}
	}
	return filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return visit(filepath.ToSlash(name))
	})
}

var steamFormats = map[string]string{
	".wav": "wav", ".bank": "fmod", ".fsb": "fmod", ".bnk": "wwise", ".wem": "wwise",
	".pak": "pak", ".utoc": "unreal-iostore", ".ucas": "unreal-iostore", ".assets": "unity",
	".ogg": "ogg", ".vpk": "vpk", ".locres": "locres", ".srt": "subtitles", ".vtt": "subtitles",
}

func inspectSteam(ctx context.Context, in steamArg) (object, error) {
	g, err := steamGame(ctx, in.AppID)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	examples := map[string][]string{}
	err = walkSteam(ctx, g.Dir, in.Path, func(name string) error {
		format := steamFormats[strings.ToLower(filepath.Ext(name))]
		if format != "" {
			counts[format]++
			if len(examples[format]) < 8 {
				examples[format] = append(examples[format], name)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	next := "Для найденных ресурсов нужен обработчик формата игры."
	if counts["wav"] > 0 {
		next = "Укажите в prepare_steam_episode файлы или директории с репликами одного персонажа. При импорте проверяется формат PCM 16 бит."
	}
	if g.ID == "2592160" {
		next += " Для профиля Dispatch доступен start_job с операцией subtitles для эпизодов из spec.yaml."
	}
	return object{"game": g, "formats": counts, "examples": examples, "next": next}, nil
}
