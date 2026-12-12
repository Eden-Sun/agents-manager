package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func TestInitAPIRefusesAReadListNamingAnUnregisteredRouteAndConfiguresNothing(t *testing.T) {
	deps.Reset()
	t.Setenv(deps.ReadRoutesEnv, "/api/drafts,/api/cutover-test/never-registered")
	dir := cutDir(t, "")
	t.Cleanup(func() {
		deps.Reset()
		db.CloseSharedRW(dir)
	})
	err := initAPI(dir, http.NotFoundHandler())
	if err == nil || !strings.Contains(err.Error(), "/api/cutover-test/never-registered") || strings.Contains(err.Error(), "/api/drafts,") {
		t.Fatalf("err = %v, want the unregistered route named alone", err)
	}
	if deps.Current() != nil {
		t.Fatal("a refused read list must stop before anything is configured")
	}
}
