package dub

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"game-dubbing/internal/activity"
)

type prepareHelper struct{ File, URL, SHA256 string }

func (r *preparation) helperSource() (prepareHelper, string, error) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	h, ok := r.Helpers[platform]
	if !ok {
		return h, "", fmt.Errorf("нет обработчика для %s", platform)
	}
	if len(h.SHA256) != 64 || strings.Trim(h.SHA256, "0123456789abcdef") != "" {
		return h, "", fmt.Errorf("некорректная SHA-256 обработчика")
	}
	if h.File != "" {
		if _, err := requiredFile(r.dir, h.File); err == nil {
			return h, filepath.Join(r.dir, h.File), nil
		} else if !os.IsNotExist(err) || h.URL == "" {
			return h, "", err
		}
	}
	u, err := url.Parse(h.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return h, "", fmt.Errorf("для загрузки обработчика нужен адрес HTTPS")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return h, "", err
	}
	name := "prepare"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return h, filepath.Join(cache, "game-dubbing", "prepare", h.SHA256, name), nil
}

func (r *preparation) fetchHelper(ctx context.Context) (string, error) {
	h, dst, err := r.helperSource()
	if err != nil {
		return "", err
	}
	if _, err = os.Stat(dst); err == nil {
		return dst, nil
	} else if !os.IsNotExist(err) || h.URL == "" {
		return "", err
	}
	activity.Action(ctx, "Загрузка обработчика "+r.Profile)
	req, err := http.NewRequestWithContext(ctx, "GET", h.URL, nil)
	if err != nil {
		return "", err
	}
	client := http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("загрузка обработчика: %s", resp.Status)
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	digest := sha256.New()
	const limit = 128 << 20
	n, err := io.Copy(io.MultiWriter(tmp, digest), io.LimitReader(resp.Body, limit+1))
	closeErr := tmp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n > limit || fmt.Sprintf("%x", digest.Sum(nil)) != h.SHA256 {
		return "", fmt.Errorf("не совпали размер или SHA-256 обработчика")
	}
	if err = os.Chmod(tmp.Name(), 0755); err != nil {
		return "", err
	}
	return dst, os.Rename(tmp.Name(), dst)
}
