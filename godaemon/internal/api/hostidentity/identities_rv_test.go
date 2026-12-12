package hostidentity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func rvCreate(t *testing.T, rig *h13Rig, body string) (map[string]any, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/identities", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return rig.rt.createIdentity(context.Background(), req, auth.Principal{Kind: auth.User})
}

func rvLc(t *testing.T, err error) *ports.LcError {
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

func rvNoSideEffects(t *testing.T, rig *h13Rig, before int) {
	t.Helper()
	if len(rig.cfg.cfg.Identities) != before {
		t.Fatalf("identities changed: %v", rig.cfg.cfg.Identities)
	}
	if len(rig.models) != 0 {
		t.Fatalf("models forgotten on refusal: %v", rig.models)
	}
	for _, e := range rig.events {
		if e.kind == "identities_changed" {
			t.Fatalf("identities_changed emitted on refusal: %+v", rig.events)
		}
	}
}

func TestRvCreateRefusesEmptyEnvValue(t *testing.T) {
	rig := h13NewRig(t, "", nil)
	_, err := rvCreate(t, rig, `{"name":"cc9","kind":"claude","env":{"CLAUDE_CONFIG_DIR":"  "}}`)
	lc := rvLc(t, err)
	if lc.Kind != ports.LcBad || !strings.Contains(lc.Message, "value is empty") {
		t.Fatalf("err = %+v, want bad empty env value", lc)
	}
	rvNoSideEffects(t, rig, 0)
}

func TestRvCreateRefusesAgyWithoutHome(t *testing.T) {
	rig := h13NewRig(t, "", nil)
	_, err := rvCreate(t, rig, `{"name":"agy1","kind":"agy","env":{}}`)
	lc := rvLc(t, err)
	if lc.Kind != ports.LcBad || !strings.Contains(lc.Message, "needs HOME") {
		t.Fatalf("err = %+v, want bad agy HOME", lc)
	}
	rvNoSideEffects(t, rig, 0)
}

func TestRvCreateRefusesReservedAg0(t *testing.T) {
	rig := h13NewRig(t, "", nil)
	_, err := rvCreate(t, rig, `{"name":"ag0","kind":"agy","env":{"HOME":"$HOME/.agy-x"}}`)
	lc := rvLc(t, err)
	if lc.Kind != ports.LcConflict || lc.Body["reason"] != "identity name is reserved" {
		t.Fatalf("err = %+v, want reserved-name conflict", lc)
	}
	rvNoSideEffects(t, rig, 0)
}

func TestRvCreateRefusesDuplicateNameOnSameHost(t *testing.T) {
	rig := h13NewRig(t, "", []config.IdentityCfg{{Name: "cc1", Kind: "claude", Host: "local"}})
	_, err := rvCreate(t, rig, `{"name":"cc1","kind":"claude","host":"local"}`)
	lc := rvLc(t, err)
	if lc.Kind != ports.LcConflict || lc.Body["reason"] != "identity name already in use" {
		t.Fatalf("err = %+v, want duplicate conflict", lc)
	}
	rvNoSideEffects(t, rig, 1)
}

func TestRvCreateMuseSucceedsAndClearsModelsAndEmits(t *testing.T) {
	rig := h13NewRig(t, "", nil)
	out, err := rvCreate(t, rig, `{"name":"mu1","kind":"muse","env":{"XDG_DATA_HOME":"~/.local/share/muse"}}`)
	if err != nil {
		t.Fatalf("create muse: %v", err)
	}
	if out["name"] != "mu1" {
		t.Fatalf("out = %v", out)
	}
	if !slices.ContainsFunc(rig.cfg.cfg.Identities, func(i config.IdentityCfg) bool { return i.Name == "mu1" && i.Kind == "muse" }) {
		t.Fatalf("identities = %v, want mu1 muse", rig.cfg.cfg.Identities)
	}
	if !slices.Equal(rig.models, []string{"mu1"}) {
		t.Fatalf("ForgetModels = %v, want [mu1]", rig.models)
	}
	found := false
	for _, e := range rig.events {
		if e.kind == "identities_changed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %+v, want identities_changed", rig.events)
	}
}

func TestRvDeleteOneHostsIdentityLeavesOtherHostsCachedRow(t *testing.T) {
	rig := h13NewRig(t, "", []config.IdentityCfg{
		{Name: "work", Kind: "codex", Host: "m4p"},
		{Name: "work", Kind: "codex", Host: "local"},
	})
	fa := portstest.NewFakeHostAuthority(nil)
	fa.SetLive("local", 1)
	fa.SetLive("m4p", 1)
	rig.rt.Hosts = h13Hosts{FakeHostAuthority: fa}
	for _, host := range []string{"local", "m4p"} {
		fence, err := fa.Fence(context.Background(), ports.HostID(host))
		if err != nil || fence == nil {
			t.Fatalf("fence %s: %v", host, err)
		}
		ht := tools.HostTools{
			CheckedAt:  "t",
			Identities: map[string]tools.IdentityInfo{"work": {}},
		}
		if !rig.tools.Publish(context.Background(), fa, host, ht, *fence) {
			t.Fatalf("seed cache for %s", host)
		}
	}
	if _, err := rig.del(context.Background(), "work", "?host=m4p"); err != nil {
		t.Fatal(err)
	}
	m4p, ok := rig.tools.Snapshot("m4p")
	if !ok {
		t.Fatal("m4p cache missing")
	}
	if _, kept := m4p.Identities["work"]; kept {
		t.Fatal("deleted host's cached row must be gone")
	}
	local, ok := rig.tools.Snapshot("local")
	if !ok {
		t.Fatal("local cache missing")
	}
	if _, kept := local.Identities["work"]; !kept {
		t.Fatal("other host's cached row must survive")
	}
	if slices.ContainsFunc(rig.cfg.cfg.Identities, func(i config.IdentityCfg) bool { return i.Name == "work" && i.HostOrLocal() == "m4p" }) {
		t.Fatalf("identities = %v, want m4p work removed", rig.cfg.cfg.Identities)
	}
}
