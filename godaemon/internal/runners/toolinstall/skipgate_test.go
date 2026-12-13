package toolinstall

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestStartRefusesDisabledKind(t *testing.T) {
	t.Parallel()
	s := &Service{d: Deps{KindDisabled: func(context.Context, string, string) bool { return true }}}
	_, err := s.Start(context.Background(), "m4p", "codex", nil)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "kind_disabled" {
		t.Fatalf("err = %v, want kind_disabled conflict", err)
	}
}
