package identitylogin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func rvLcErr(t *testing.T, err error) *ports.LcError {
	t.Helper()
	if err == nil {
		t.Fatal("want error")
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("err = %T %v, want LcError", err, err)
	}
	return lc
}

func TestRvCc0LogoutOnHostWithoutCc0IsNotFoundAndSendsNothing(t *testing.T) {
	rig := rvNewRig(t)
	_, err := rig.svc.Auth(context.Background(), "m4p", "cc0", true)
	lc := rvLcErr(t, err)
	if lc.Kind != ports.LcNotFound || lc.Message != "identity" {
		t.Fatalf("err = %+v, want 404 identity", lc)
	}
	if opens, _, sent := rig.shells.snapshot(); opens != 0 || len(sent) != 0 {
		t.Fatalf("opens=%d sent=%v, want nothing sent", opens, sent)
	}
}

func TestRvLoginWithoutCliIsConflictAndOpensNoPane(t *testing.T) {
	rig := rvNewRig(t)
	_, err := rig.svc.Auth(context.Background(), "m4p", "cc1", false)
	lc := rvLcErr(t, err)
	if lc.Kind != ports.LcConflict {
		t.Fatalf("err = %+v, want conflict", lc)
	}
	desc := lc.Body["reason"]
	if desc != "identity_login_unavailable" {
		t.Fatalf("error desc = %v, want identity_login_unavailable", desc)
	}
	if opens, _, sent := rig.shells.snapshot(); opens != 0 || len(sent) != 0 {
		t.Fatalf("opens=%d sent=%v, want no pane opened", opens, sent)
	}
}

func TestRvLogoutKindUnknownKindIsBadRequest(t *testing.T) {
	rig := rvNewRig(t)
	_, err := rig.svc.LogoutKind(context.Background(), "local", "bogus-kind")
	lc := rvLcErr(t, err)
	if lc.Kind != ports.LcBad {
		t.Fatalf("err = %+v, want bad request", lc)
	}
	if opens, _, _ := rig.shells.snapshot(); opens != 0 {
		t.Fatalf("opens=%d, want no pane for unknown kind", opens)
	}
}

func TestRvLogoutKindUnknownHostIsNotFound(t *testing.T) {
	rig := rvNewRig(t)
	_, err := rig.svc.LogoutKind(context.Background(), "no-such-host", "claude")
	lc := rvLcErr(t, err)
	if lc.Kind != ports.LcNotFound || !strings.Contains(lc.Message, "host") {
		t.Fatalf("err = %+v, want 404 host", lc)
	}
	if opens, _, _ := rig.shells.snapshot(); opens != 0 {
		t.Fatalf("opens=%d, want no pane for unknown host", opens)
	}
}
