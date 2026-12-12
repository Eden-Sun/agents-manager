package setup

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestRefreshGuardRejectsTruncatedValidBase64BeforeWriting(t *testing.T) {
	h := newHarness(t, "")
	raw := []byte(`{"hooks":{"Interrupt":[]`)
	encoded := base64.StdEncoding.EncodeToString(raw)
	if strings.Contains(encoded, "=") {
		t.Fatal("truncated base64 prefix must end on a full group")
	}
	h.exec.handler = func(_ string, cmd string, _ []byte) (ports.ExecResult, error) {
		if strings.Contains(cmd, "AM_SIG:") {
			return ports.ExecResult{Stdout: "AM_SIG:previous\nAM_SETTINGS\n" + encoded + "\n", StdoutTruncated: true}, nil
		}
		return ports.ExecResult{Stdout: "AM_GUARD_WRITTEN\n"}, nil
	}
	host, ok := h.hosts.Lookup(context.Background(), "box")
	if !ok {
		t.Fatal("missing host")
	}
	changed, _, err := h.refreshGuardBot(context.Background(), host, "UTC", GuardBot{Bot: testBot("claude")}, nil)
	if err == nil || changed || len(h.exec.calls) != 1 {
		t.Fatalf("changed=%v err=%v calls=%d", changed, err, len(h.exec.calls))
	}
}
