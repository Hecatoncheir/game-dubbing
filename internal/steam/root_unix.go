//go:build !windows

package steam

import (
	"path/filepath"
	"runtime"
)

func steamRoots(home string) []string {
	if runtime.GOOS == "darwin" {
		return []string{filepath.Join(home, "Library/Application Support/Steam")}
	}
	return []string{filepath.Join(home, ".local/share/Steam"), filepath.Join(home, ".steam/steam"), filepath.Join(home, ".var/app/com.valvesoftware.Steam/.local/share/Steam")}
}
