package steam

import (
	"golang.org/x/sys/windows/registry"
	"os"
	"path/filepath"
)

func steamRoots(_ string) []string {
	var roots []string
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Valve\Steam`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		if path, _, err := k.GetStringValue("SteamPath"); err == nil {
			roots = append(roots, filepath.FromSlash(path))
		}
	}
	for _, key := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
		if dir := os.Getenv(key); dir != "" {
			roots = append(roots, filepath.Join(dir, "Steam"))
		}
	}
	return roots
}
