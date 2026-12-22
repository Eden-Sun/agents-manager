package cclass

import (
	"context"
	"net/http"
	"testing"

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
