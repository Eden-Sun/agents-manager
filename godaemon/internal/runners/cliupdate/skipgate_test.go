package cliupdate

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestStartChainedRefusesDisabledKind(t *testing.T) {
	t.Parallel()
	s := &Service{d: Deps{KindDisabled: func(context.Context, string, string) bool { return true }}}
	kind := "codex"
	_, err := s.StartChained(context.Background(), http.Header{}, "m4p", &kind, nil, nil, nil)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "kind_disabled" {
		t.Fatalf("err = %v, want kind_disabled conflict", err)
	}
}
