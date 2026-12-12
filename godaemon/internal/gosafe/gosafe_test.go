package gosafe

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestRecoverLogsAPanicAndLetsTheProcessLiveOn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer Recover("gosafe.test")
		panic("boom")
	}()
	<-done
	if !strings.Contains(buf.String(), "goroutine panicked") || !strings.Contains(buf.String(), "boom") || !strings.Contains(buf.String(), "gosafe.test") {
		t.Fatalf("panic not logged: %q", buf.String())
	}
}
