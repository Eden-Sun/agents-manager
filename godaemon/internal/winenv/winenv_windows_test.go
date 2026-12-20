package winenv

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStdoutOfTimeoutUnblocksDespiteGrandchildHoldingStdout(t *testing.T) {
	shim := filepath.Join(t.TempDir(), "hang.cmd")
	if err := os.WriteFile(shim, []byte("@echo start\r\nping -n 20 127.0.0.1\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := StdoutOf(context.Background(), shim, nil, nil, time.Second)
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("StdoutOf took %v; WaitDelay should unblock it shortly after the timeout", elapsed)
	}
}
