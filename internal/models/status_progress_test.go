package models

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"game-dubbing/internal/activity"
)

func TestModelChecksumReportsReadProgressAndCanBeCanceled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weights")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(17 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var fractions []float64
	ctx := activity.ObserveChecks(context.Background(), func(label string, f float64) {
		if label != "веса" {
			t.Fatal(label)
		}
		fractions = append(fractions, f)
	})
	if got := checkDigest(activity.CheckRange(ctx, "веса", .2, .8), path); got == "" || got != digest(path) {
		t.Fatal(got)
	}
	if len(fractions) < 3 || fractions[0] != .2 || fractions[1] <= .2 || fractions[1] >= .8 || fractions[len(fractions)-1] != .8 {
		t.Fatal(fractions)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelCtx = activity.ObserveChecks(cancelCtx, func(string, float64) { cancel() })
	if got := checkDigest(cancelCtx, path); got != "" {
		t.Fatal("сумма незавершённой проверки", got)
	}
}
