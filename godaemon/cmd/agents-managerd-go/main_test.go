package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
)

func TestRunRefusesRustPort(t *testing.T) {
	err := run([]string{"--port", "7788", "--data-dir", t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("port 7788 must be refused, got %v", err)
	}
}

func TestDefaultPortAvoidsRustDaemon(t *testing.T) {
	if defaultPort != 7791 {
		t.Fatalf("defaultPort = %d, want 7791", defaultPort)
	}
}

func TestRunRejectsOutOfRangePort(t *testing.T) {
	for _, p := range []string{"0", "65536"} {
		if err := run([]string{"--port", p, "--data-dir", t.TempDir()}); err == nil {
			t.Fatalf("port %s must be rejected", p)
		}
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--port", "7791", "--data-dir", dir}); err == nil {
		t.Fatal("invalid config.toml must abort startup")
	}
}

func TestDispatchRunsRegisteredSubcommand(t *testing.T) {
	cli.Register("main-test-sub", func(args []string, _ io.Reader, stdout, _ io.Writer) int {
		_, _ = io.WriteString(stdout, strings.Join(args, ","))
		return 3
	})
	var out bytes.Buffer
	code, ok := dispatch([]string{"main-test-sub", "a", "b"}, nil, &out, io.Discard)
	if !ok || code != 3 || out.String() != "a,b" {
		t.Fatalf("dispatch = (%d, %v) out=%q", code, ok, out.String())
	}
}

func TestDispatchLeavesServeArgsAlone(t *testing.T) {
	for _, args := range [][]string{nil, {"--port", "7791"}, {"--live", "--data-dir", "/tmp/x"}} {
		if _, ok := dispatch(args, nil, io.Discard, io.Discard); ok {
			t.Fatalf("dispatch(%v) must fall through to serve", args)
		}
	}
}

func TestRunRejectsBadUpstream(t *testing.T) {
	if err := run([]string{"--upstream", "not-a-url", "--data-dir", t.TempDir()}); err == nil {
		t.Fatal("a bad --upstream must abort startup")
	}
}
