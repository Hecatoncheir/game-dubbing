package models

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCosyInstallPublishesOnlyCompleteEnvironment(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	install := func(ctx context.Context, payload string, err error) error {
		return installModelDir(ctx, dir, func(tmp string) error {
			if e := os.WriteFile(filepath.Join(tmp, "ready"), []byte(payload), 0600); e != nil {
				return e
			}
			return err
		})
	}
	ctx := context.Background()
	if err := install(ctx, "1", nil); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, fail := range []error{install(cancelled, "2", nil), install(ctx, "2", errors.New("установка прервана"))} {
		if fail == nil {
			t.Fatal("ожидалась ошибка")
		}
	}
	read := func(want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "ready"))
		if err != nil || string(data) != want {
			t.Fatal(string(data), err)
		}
	}
	read("1")
	if err := install(ctx, "3", nil); err != nil {
		t.Fatal(err)
	}
	read("3")
}

func TestCosyDetectsReplacedOrMissingWeights(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weights")
	if err := os.WriteFile(path, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	hash := digest(path)
	if !modelWeightReady(context.Background(), path, hash) || !modelWeightReady(context.Background(), path, hash) {
		t.Fatal("не удалось подтвердить веса")
	}
	if err := os.WriteFile(path+".tmp", []byte("error"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	if modelWeightReady(context.Background(), path, hash) {
		t.Fatal("повреждённые веса отмечены как готовые")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if modelWeightReady(context.Background(), path, hash) {
		t.Fatal("пропавшие веса отмечены как готовые")
	}
}
