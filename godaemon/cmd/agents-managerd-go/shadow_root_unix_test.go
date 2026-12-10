//go:build unix

package main

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestShadowChmodOnAFIFODoesNotBlock(t *testing.T) {
	c := shadowCore(t, nil)
	fifo := filepath.Join(c.shadowRoot, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- c.rt.LocalFS.Chmod(context.Background(), fifo, 0o600) }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Chmod on a FIFO must be refused")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Chmod blocked opening a FIFO with no writer")
	}
}
