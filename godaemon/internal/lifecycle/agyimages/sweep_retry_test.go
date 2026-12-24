package agyimages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSweepKeepsTheRowOfAnImageItCouldNotRemoveSoTheNextSweepRetries(t *testing.T) {
	d := store(t, "")
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	stuck := filepath.Join(t.TempDir(), "stuck.png")
	if err := os.WriteFile(stuck, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	addImage(t, d, "b1", "stuck", 10, "2026-11-26T10:00:00.000Z", stuck)
	Sweep(ctx, d, now, func(context.Context, string) error { return errors.New("device busy") })
	if known, _ := KnownHashes(ctx, d, "b1"); len(known) != 1 {
		t.Fatalf("the row of a file still on disk was dropped: %v", known)
	}
	Sweep(ctx, d, now, func(_ context.Context, p string) error { return os.Remove(p) })
	if known, _ := KnownHashes(ctx, d, "b1"); len(known) != 0 {
		t.Fatalf("the retry did not drop the row: %v", known)
	}
	if _, err := os.Stat(stuck); !os.IsNotExist(err) {
		t.Fatalf("the retry did not remove the file: %v", err)
	}
}
