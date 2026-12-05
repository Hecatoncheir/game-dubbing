package dispatch

import (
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
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, repakURL, nil)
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
	archive, err := os.Create(filepath.Join(tmp, "repak.tar.xz"))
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
	if fmt.Sprintf("%x", h.Sum(nil)) != repakSHA {
		return fmt.Errorf("не совпала SHA-256 архива repak")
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
