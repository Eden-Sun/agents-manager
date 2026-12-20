//go:build unix

package cclass

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func TestPR4PromoteRefusesNonUserPrincipals(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	for _, tc := range []struct {
		name string
		kind auth.Kind
	}{{"child", auth.Child}, {"service", auth.Service}} {
		t.Run(tc.name, func(t *testing.T) {
			got := promoteCall(e, tc.kind, child, "")
			if got.status != http.StatusForbidden || got.body["reason"] != "user_only" || len(fp.calls) != 0 {
				t.Fatalf("status=%d body=%v promoter calls=%v", got.status, got.body, fp.calls)
			}
		})
	}
}

func TestPR4PromoteRefusesWhenHandoffCannotBeRead(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	if err := e.conn.Close(); err != nil {
		t.Fatal(err)
	}
	got := promoteCall(e, auth.User, child, "")
	if got.status != http.StatusBadGateway || !strings.Contains(got.raw, "cannot tell whether") || len(fp.calls) != 0 {
		t.Fatalf("status=%d body=%s promoter calls=%v", got.status, got.raw, fp.calls)
	}
}

func TestPR4PromoteRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	got := promoteCall(e, auth.User, child, "")
	if got.status != http.StatusUnprocessableEntity || got.body["reason"] != "unsupported_on_windows" || len(fp.calls) != 0 {
		t.Fatalf("status=%d body=%v promoter calls=%v", got.status, got.body, fp.calls)
	}
}
