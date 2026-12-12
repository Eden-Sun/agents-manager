package cclass

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

type pr3PanicPromoter struct{}

func (pr3PanicPromoter) Promote(context.Context, string, PromoteRequest) (map[string]any, error) {
	panic("pr3 promoter boom")
}

func TestPR3PanickingPromoteBecomesUpstream502(t *testing.T) {
	e := newEnv(t)
	e.rt.Promoter = pr3PanicPromoter{}
	child := e.bot("child")
	got := promoteCall(e, auth.User, child, "")
	if got.status != http.StatusBadGateway {
		t.Fatalf("status = %d body=%v, want 502", got.status, got.body)
	}
	if got.body["error"] != "upstream" {
		t.Fatalf("error = %v, want upstream", got.body["error"])
	}
	msg, _ := got.body["message"].(string)
	if !strings.Contains(msg, "panicked") || !strings.Contains(msg, "pr3 promoter boom") {
		t.Fatalf("message = %q, want panic detail", msg)
	}
}
