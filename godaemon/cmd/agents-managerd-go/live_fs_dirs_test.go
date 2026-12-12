//go:build unix

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestLiveMakesFoldersAndShadowStillRefuses(t *testing.T) {
	_, h := liveL2Core(t, &liveL2Herdr{})
	if deps.Current().Refuse != nil {
		t.Error("live routes still go through the shadow refusal list")
	}
	parent := filepath.Join(os.Getenv("HOME"), "work")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"parent": parent, "name": "made", "extra": "ignored"})
	ui := map[string]string{"X-AM-Token": "fake-ui"}
	if code, got := liveL2Post(t, h, "/api/fs/dirs", "application/json", string(body), ui); code != 200 {
		t.Errorf("live: %d %s", code, got)
	}
	if info, err := os.Stat(filepath.Join(parent, "made")); err != nil || !info.IsDir() {
		t.Errorf("folder missing: %v", err)
	}
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		{`{"host":"nowhere","name":"x"}`, 404, `"what":"host"`},
		{`{"parent":"~"}`, 422, "missing field `name`"},
		{string(body), 409, "already_exists"},
	} {
		if code, got := liveL2Post(t, h, "/api/fs/dirs", "application/json", tc.body, ui); code != tc.code || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %d %s", tc.body, code, got)
		}
	}
	for route := range shadowRefusedRoutes {
		method, pattern, _ := strings.Cut(route, " ")
		if shadowRefuseRoute(method, pattern) == nil {
			t.Errorf("shadow lets %s through", route)
		}
	}
	if !shadowRefusedRoutes["POST /api/fs/dirs"] {
		t.Error("shadow no longer refuses to create folders outside its directory")
	}
}
