package cclass

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

type fakeTurbo struct{ changed int }

func (f *fakeTurbo) Counts(context.Context) (turbo.Counts, error) {
	return turbo.Counts{Switched: 3, Waiting: 2, Excluded: 4}, nil
}

func (f *fakeTurbo) Changed() { f.changed++ }

func TestTurboSettingsKeepTheFieldsThePutLeavesOut(t *testing.T) {
	e := newEnv(t)
	e.routed()
	expect := func(method, body, want string) {
		t.Helper()
		if w := send(method, "/api/settings/turbo", body, userHeaders()); w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("%s %s = %d %s, want %s", method, body, w.Code, w.Body, want)
		}
	}
	expect(http.MethodGet, "", `{"enabled":false,"model":"fable","skip_identities":[],"counts":{"switched":0,"waiting":0,"excluded":0}}`)
	expect(http.MethodPut, `{"skip_identities":[" cc1 ","default","cc1",""]}`, `{"enabled":false,"model":"fable","skip_identities":["cc1","default"],"counts":{"switched":0,"waiting":0,"excluded":0}}`)
	port := &fakeTurbo{}
	e.rt.Turbo = port
	Configure(*e.rt)
	expect(http.MethodPut, `{"enabled":true}`, `{"enabled":true,"model":"fable","skip_identities":["cc1","default"],"counts":{"switched":3,"waiting":2,"excluded":4}}`)
	expect(http.MethodPut, `{"skip_identities":[]}`, `{"enabled":true,"model":"fable","skip_identities":[],"counts":{"switched":3,"waiting":2,"excluded":4}}`)
	if port.changed != 2 {
		t.Fatalf("changed = %d, want one per PUT", port.changed)
	}
}

func TestTurboSkipIdentitiesAreStoredAndReturnedByAccount(t *testing.T) {
	e := newEnv(t)
	e.rt.TurboSkip = func(_ context.Context, names []string) []string {
		return turbo.SkipAccounts(names, []quota.IdentityCfg{{Name: "cc0", Kind: "claude", Env: map[string]string{}}})
	}
	e.routed()
	stored := func() []string {
		t.Helper()
		cfg, err := e.rt.Config.Fresh(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Turbo.SkipIdentities
	}
	const counts = `,"counts":{"switched":0,"waiting":0,"excluded":0}}`
	w := send(http.MethodPut, "/api/settings/turbo", `{"skip_identities":["cc0","cc1","default"]}`, userHeaders())
	if want := `{"enabled":false,"model":"fable","skip_identities":["default","cc1"]` + counts; w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("PUT = %d %s, want %s", w.Code, w.Body, want)
	}
	if got := stored(); !slices.Equal(got, []string{"default", "cc1"}) {
		t.Fatalf("stored %v", got)
	}
	if err := e.rt.Config.Update(e.ctx, func(cfg *config.Config) error {
		cfg.Turbo.SkipIdentities = []string{"cc0"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w = send(http.MethodGet, "/api/settings/turbo", "", userHeaders())
	if want := `{"enabled":false,"model":"fable","skip_identities":["default"]` + counts; w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("GET = %d %s, want %s", w.Code, w.Body, want)
	}
	if got := stored(); !slices.Equal(got, []string{"cc0"}) {
		t.Fatalf("a GET rewrote the stored list: %v", got)
	}
	w = send(http.MethodPut, "/api/settings/turbo", `{"enabled":true}`, userHeaders())
	if got := stored(); w.Code != http.StatusOK || !slices.Equal(got, []string{"cc0"}) {
		t.Fatalf("a PUT without skip_identities rewrote the stored list: %d %v", w.Code, got)
	}
}

func TestDangerousRmSettingIsOffUntilTheUserTurnsItOn(t *testing.T) {
	e := newEnv(t)
	e.routed()
	for _, c := range [][3]string{
		{http.MethodGet, "", `{"auto_approve":false}`},
		{http.MethodPut, `{}`, `{"auto_approve":false}`},
		{http.MethodPut, `{"auto_approve":true}`, `{"auto_approve":true}`},
		{http.MethodGet, "", `{"auto_approve":true}`},
		{http.MethodPut, `{"auto_approve":false}`, `{"auto_approve":false}`},
	} {
		if w := send(c[0], "/api/settings/dangerous-rm", c[1], userHeaders()); w.Code != http.StatusOK || w.Body.String() != c[2] {
			t.Fatalf("%s %s = %d %s, want %s", c[0], c[1], w.Code, w.Body, c[2])
		}
	}
}
