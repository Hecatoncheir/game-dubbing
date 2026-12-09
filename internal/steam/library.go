package steam

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Steam хранит библиотеку и манифесты приложений в текстовом формате KeyValues.
var token = regexp.MustCompile(`//[^\n]*|"(?:\\.|[^"\\])*"|[{}]|[^\s{}"]+`)
var unescape = strings.NewReplacer(`\"`, `"`, `\\`, `\`)

func fields(path string, visit func([]string, string, string)) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var parents []string
	var key string
	pending := false
	for _, part := range token.FindAllString(string(raw), -1) {
		switch {
		case strings.HasPrefix(part, "//"):
			continue
		case part == "{" && pending:
			parents = append(parents, key)
			pending = false
		case part == "}" && !pending && len(parents) > 0:
			parents = parents[:len(parents)-1]
		case part == "{" || part == "}":
			return fmt.Errorf("повреждена структура %s", path)
		default:
			value := part
			if len(part) >= 2 && part[0] == '"' {
				value = unescape.Replace(part[1 : len(part)-1])
			}
			if pending {
				visit(parents, key, value)
			} else {
				key = strings.ToLower(value)
			}
			pending = !pending
		}
	}
	if pending || len(parents) != 0 {
		return fmt.Errorf("неполный манифест %s", path)
	}
	return nil
}

type Game struct {
	ID   string `json:"app_id"`
	Name string `json:"name"`
	Dir  string `json:"directory"`
}

func installed(manifest string) (Game, bool, error) {
	var g Game
	var dir, state string
	err := fields(manifest, func(parents []string, key, value string) {
		if len(parents) != 1 || parents[0] != "appstate" {
			return
		}
		switch key {
		case "appid":
			g.ID = value
		case "name":
			g.Name = value
		case "installdir":
			dir = value
		case "stateflags":
			state = value
		}
	})
	if err != nil {
		return g, false, err
	}
	_, err = strconv.ParseUint(g.ID, 10, 32)
	if err != nil || filepath.Base(manifest) != "appmanifest_"+g.ID+".acf" || g.Name == "" || !filepath.IsLocal(dir) || dir == "." || filepath.Base(dir) != dir {
		return g, false, fmt.Errorf("неполные сведения об игре в %s", manifest)
	}
	if state != "" {
		flags, err := strconv.ParseUint(state, 10, 64)
		if err != nil {
			return g, false, fmt.Errorf("неверное состояние установки в %s", manifest)
		}
		if flags&4 == 0 {
			return g, false, nil
		}
	}
	g.Dir = filepath.Join(filepath.Dir(manifest), "common", dir)
	g.Dir, err = filepath.EvalSymlinks(g.Dir)
	if os.IsNotExist(err) {
		return g, false, nil
	}
	if err != nil {
		return g, false, err
	}
	info, err := os.Stat(g.Dir)
	if os.IsNotExist(err) {
		return g, false, nil
	}
	return g, err == nil && info.IsDir(), err
}

func Games(ctx context.Context) ([]Game, []string, error) {
	games, _, warnings, err := Discover(ctx)
	return games, warnings, err
}

func Discover(ctx context.Context) ([]Game, []string, []string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, nil, err
	}
	roots := steamRoots(home)
	if root := os.Getenv("GAME_DUBBING_STEAM_ROOT"); root != "" {
		roots = []string{root}
	}
	libraries := slices.Clone(roots)
	warnings := []string{}
	for _, root := range roots {
		err := fields(filepath.Join(root, "steamapps/libraryfolders.vdf"), func(p []string, key, value string) {
			_, numericErr := strconv.Atoi(key)
			if len(p) == 1 && p[0] == "libraryfolders" && numericErr == nil && filepath.IsAbs(value) {
				libraries = append(libraries, value)
			}
			if len(p) == 2 && p[0] == "libraryfolders" && key == "path" && filepath.IsAbs(value) {
				libraries = append(libraries, value)
			}
		})
		if err != nil && !os.IsNotExist(err) {
			warnings = append(warnings, err.Error())
		}
	}
	seen := map[string]bool{}
	games := []Game{}
	var detected []string
	for _, root := range libraries {
		apps, err := filepath.EvalSymlinks(filepath.Join(root, "steamapps"))
		if os.IsNotExist(err) || seen[apps] {
			continue
		}
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		seen[apps] = true
		detected = append(detected, filepath.Dir(apps))
		entries, err := os.ReadDir(apps)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return nil, detected, warnings, err
			}
			if !strings.HasPrefix(e.Name(), "appmanifest_") || !strings.HasSuffix(e.Name(), ".acf") || !e.Type().IsRegular() {
				continue
			}
			g, ok, err := installed(filepath.Join(apps, e.Name()))
			if err != nil {
				warnings = append(warnings, err.Error())
			} else if ok && !seen[g.ID] {
				seen[g.ID] = true
				games = append(games, g)
			}
		}
	}
	slices.SortFunc(games, func(a, b Game) int { return strings.Compare(a.Name, b.Name) })
	return games, detected, warnings, ctx.Err()
}
