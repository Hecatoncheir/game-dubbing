package dispatch

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

func repakDir() (string, error) {
	root, err := os.UserCacheDir()
	return filepath.Join(root, "dispatch-dub", "tools", "repak"), err
}

func RepakPath() (string, error) {
	if path, err := exec.LookPath("repak"); err == nil {
		return path, nil
	}
	dir, err := repakDir()
	if err != nil {
		return "", err
	}
	name := filepath.Join(dir, "repak")
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("для архивов Dispatch установите repak в PATH или в %s", name)
}

const repakURL = "https://github.com/trumank/repak/releases/download/v0.2.3/repak_cli-x86_64-unknown-linux-gnu.tar.xz"
const repakSHA = "933bdb8e26f34e8fd70ea50201efca39df041de58aa83b1cd6eb83da124a2046"

func InstallRepak(ctx context.Context) error {
	if _, err := RepakPath(); err == nil {
		return nil
	}
	url, digest := repakURL, repakSHA
	if runtime.GOOS == "windows" {
		url = "https://github.com/trumank/repak/releases/download/v0.2.3/repak_cli-x86_64-pc-windows-msvc.zip"
		digest = "6720d602144d75df477a99d5bedb6ea780997546afc335901d4937cafeaa73fa"
	}
	if (runtime.GOOS != "linux" && runtime.GOOS != "windows") || runtime.GOARCH != "amd64" {
		return fmt.Errorf("установите repak для своей платформы в PATH")
	}
	dir, err := repakDir()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".repak-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("загрузка repak: %s", resp.Status)
	}
	archive, err := os.Create(filepath.Join(tmp, "archive"))
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(archive, h), io.LimitReader(resp.Body, 32<<20))
	closeErr := archive.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != digest {
		return fmt.Errorf("не совпала SHA-256 архива repak")
	}
	if runtime.GOOS == "windows" {
		return installRepakZip(archive.Name(), tmp, dir)
	}
	cmd := exec.CommandContext(ctx, "tar", "-xJf", archive.Name(), "-C", tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("распаковка repak: %w (%s)", err, out)
	}
	for _, name := range []string{"LICENSE-MIT", "LICENSE-APACHE", "repak"} {
		if err = os.Rename(filepath.Join(tmp, "repak_cli-x86_64-unknown-linux-gnu", name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func installRepakZip(name, tmp, dest string) error {
	archive, err := zip.OpenReader(name)
	if err != nil {
		return err
	}
	defer archive.Close()
	for _, wanted := range []string{"LICENSE-MIT", "LICENSE-APACHE", "repak.exe"} {
		var item *zip.File
		for _, f := range archive.File {
			if filepath.Base(f.Name) == wanted {
				item = f
				break
			}
		}
		if item == nil {
			return fmt.Errorf("в архиве repak отсутствует %s", wanted)
		}
		f, err := item.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(f, 32<<20))
		f.Close()
		if err != nil {
			return err
		}
		path := filepath.Join(tmp, wanted)
		if err = os.WriteFile(path, data, 0755); err != nil {
			return err
		}
		if err = os.Rename(path, filepath.Join(dest, wanted)); err != nil {
			return err
		}
	}
	return nil
}
