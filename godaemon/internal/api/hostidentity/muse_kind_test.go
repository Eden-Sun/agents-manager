package hostidentity

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestNewIdentityAcceptsMuseAndRefusesMuseClaude(t *testing.T) {
	if err := checkNewIdentity(newIdentity{Name: "mu1", Kind: "muse", Env: map[string]string{"XDG_CONFIG_HOME": "$HOME/.muse-mu1"}}); err != nil {
		t.Fatalf("muse identity refused: %v", err)
	}
	err := checkNewIdentity(newIdentity{Name: "mc1", Kind: "muse-claude"})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcBad || lc.Message != "kind must be claude, codex, grok, agy or muse" {
		t.Fatalf("muse-claude identity = %#v, want 400 naming the five identity kinds", err)
	}
}
