// Package dispatch связывает ресурсы локализации Dispatch с репликами и кат-сценами.
package dispatch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"game-dubbing/internal/activity"
	"game-dubbing/internal/unreal"
)

var chunkName = regexp.MustCompile(`^pakchunk([0-9]+)-WindowsNoEditor(?:_[0-9]+)?(_P)?\.pak$`)

func unpack(ctx context.Context, steam, tmp string, episodes []int) error {
	exe, err := RepakPath()
	if err != nil {
		return err
	}
	key := strings.TrimSpace(os.Getenv("DISPATCH_AES_KEY"))
	if key == "" {
		dir, e := os.UserConfigDir()
		if e != nil {
			return e
		}
		name := filepath.Join(dir, "game-dubbing", "dispatch.key")
		v, e := os.ReadFile(name)
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		key = strings.TrimSpace(string(v))
		if key == "" {
			return fmt.Errorf("задайте DISPATCH_AES_KEY или укажите ключ архивов Dispatch в %s", name)
		}
	}
	paks := filepath.Join(steam, "Dispatch", "Content", "Paks")
	files, err := os.ReadDir(paks)
	if err != nil {
		return err
	}
	present := map[int]bool{}
	for _, f := range files {
		m := chunkName.FindStringSubmatch(f.Name())
		if m == nil {
			continue
		}
		chunk, _ := strconv.Atoi(m[1])
		if chunk%2 != 0 || chunk > 16 {
			continue
		}
		ep := chunk / 2
		target := fmt.Sprintf("%d", 100+ep)
		catalogs := []string{target}
		if chunk == 0 {
			catalogs = []string{"Shared", "OtherContent"}
		}
		args := []string{"--aes-key", key, "unpack", "-q", "-f", "-o", tmp}
		for _, c := range catalogs {
			prefix := "Dispatch/Content/Localization/" + c + "/"
			for _, rel := range []string{"en/" + c + ".locres", "ru/" + c + ".locres", "ru/" + c + ".po"} {
				args = append(args, "-i", prefix+rel)
			}
		}
		if slices.Contains(episodes, ep) {
			present[ep] = true
			args = append(args, "-i", "Dispatch/Plugins/DispatchEp"+target+"/Content/Story/Sequences/")
		}
		args = append(args, filepath.Join(paks, f.Name()))
		activity.Action(ctx, "Извлечение субтитров из "+f.Name())
		cmd := exec.CommandContext(ctx, exe, args...)
		output, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("чтение %s: %w (%s)", f.Name(), err, strings.ReplaceAll(strings.TrimSpace(string(output)), key, "***"))
		}
	}
	for _, ep := range episodes {
		if !present[ep] {
			return fmt.Errorf("в каталоге %s не найден архив эпизода %d", paks, ep)
		}
	}
	return nil
}

// Catalogs извлекает таблицы переводов из установленной копии игры.
func Catalogs(ctx context.Context, steam string) (map[string][2]map[string]string, error) {
	tmp, err := os.MkdirTemp("", "dispatch-locres-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err = unpack(ctx, steam, tmp, nil); err != nil {
		return nil, err
	}
	base := filepath.Join(tmp, "Dispatch", "Content", "Localization")
	dirs, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	out := map[string][2]map[string]string{}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		var pair [2]map[string]string
		for i, lang := range []string{"en", "ru"} {
			raw, err := os.ReadFile(filepath.Join(base, name, lang, name+".locres"))
			if os.IsNotExist(err) && i == 1 {
				continue
			}
			if err != nil {
				return nil, err
			}
			pair[i], err = unreal.Localization(raw, "Line")
			if err != nil {
				return nil, err
			}
		}
		out[name] = pair
	}
	return out, nil
}

// SubtitlePart выбирает одну часть составного субтитра или строку целиком.
func SubtitlePart(text string, part int) string {
	if part == 0 {
		return plain(text)
	}
	parts := strings.Split(text, "|")
	if part < 1 || part > len(parts) {
		return ""
	}
	return plain(parts[part-1])
}
