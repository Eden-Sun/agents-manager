package depstest_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
)

func TestLiveIsTheConfigurationProductionRuns(t *testing.T) {
	u := depstest.Live(t, deps.Deps{})
	d := deps.Current()
	if d == nil || !d.Standalone || !d.Live || d.Upstream == nil {
		t.Fatalf("configured %+v", d)
	}
	w := httptest.NewRecorder()
	deps.Proxy(w, httptest.NewRequest(http.MethodGet, "/api/nowhere", nil))
	if w.Code != http.StatusBadGateway || w.Body.String() != `{"error":"not_handled_in_go","method":"GET","path":"/api/nowhere"}` {
		t.Fatalf("unhandled = %d %s", w.Code, w.Body)
	}
	if got := u.Seen(); !reflect.DeepEqual(got, []string{"GET /api/nowhere"}) {
		t.Fatalf("seen %v", got)
	}
}

func TestEmitterRecordsWhatTheBusWouldCarry(t *testing.T) {
	e := depstest.Emitter(t)
	if !deps.CanEmit() {
		t.Fatal("no emitter")
	}
	deps.EmitAfterCommit("kind_changed", map[string]any{"kind": "grok"})()
	if got := e.Seen(); !reflect.DeepEqual(got, []string{`{"kind":"kind_changed","payload":{"kind":"grok"}}`}) {
		t.Fatalf("seen %v", got)
	}
}
