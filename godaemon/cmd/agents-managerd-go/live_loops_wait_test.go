package main

import (
	"sync"
	"testing"
	"time"
)

func waitLoopsEntered(t *testing.T, started *sync.Map, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var missing []string
		for name := range knownLoops {
			if name == "herdr-maintenance" || name == "codex-live" {
				continue
			}
			if _, ok := started.Load(name); !ok {
				missing = append(missing, name)
			}
		}
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("loops not entered within %v: %v", timeout, missing)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
