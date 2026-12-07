package models

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Веса CPU и CUDA общие. При повторном открытии меню внутри одного запуска
// не перечитываем несколько гигабайт, если проверенный файл остался прежним.
var checkedWeights sync.Map

func modelWeightReady(ctx context.Context, path, checksum string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	key := path + ":" + checksum
	if previous, ok := checkedWeights.Load(key); ok {
		old := previous.(os.FileInfo)
		if os.SameFile(info, old) && info.Size() == old.Size() && info.ModTime() == old.ModTime() {
			return true
		}
	}
	if checkDigest(ctx, path) != checksum {
		return false
	}
	checkedWeights.Store(key, info)
	return true
}

// Сначала полностью готовим замену. При восстановлении существующего каталога
// атомарный обмен оставляет старую установку доступной вплоть до публикации.
func installModelDir(ctx context.Context, dir string, build func(string) error) error {
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := build(tmp); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err == nil {
		return nil
	} else if !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	return unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dir, unix.RENAME_EXCHANGE)
}

func lockModelInstall(ctx context.Context, root string) (*os.File, error) {
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(root, "install.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			lock.Close()
			return nil, fmt.Errorf("блокировка установки моделей: %w", err)
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
