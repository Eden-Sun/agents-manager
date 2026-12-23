package depstest

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type Unhandled struct {
	mu   sync.Mutex
	seen []string
}

func (u *Unhandled) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.seen = append(u.seen, r.Method+" "+r.URL.Path)
	u.mu.Unlock()
	body, _ := json.Marshal(struct {
		Error  string `json:"error"`
		Method string `json:"method"`
		Path   string `json:"path"`
	}{"not_handled_in_go", r.Method, r.URL.Path})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write(body)
}

func (u *Unhandled) Seen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.seen...)
}

func (u *Unhandled) Reset() {
	u.mu.Lock()
	u.seen = nil
	u.mu.Unlock()
}

func Live(t testing.TB, d deps.Deps) *Unhandled {
	t.Helper()
	u := &Unhandled{}
	d.Standalone, d.Live, d.Upstream = true, true, u
	deps.Configure(d)
	t.Cleanup(deps.Reset)
	return u
}

type Events struct {
	mu   sync.Mutex
	seen []string
}

func (e *Events) Seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.seen...)
}

func Emitter(t testing.TB) *Events {
	t.Helper()
	e := &Events{}
	deps.SetEmitter(&deps.Emitter{Local: func(_ context.Context, kind string, payload any) error {
		body, err := json.Marshal(struct {
			Kind    string `json:"kind"`
			Payload any    `json:"payload"`
		}{kind, payload})
		if err != nil {
			return err
		}
		e.mu.Lock()
		e.seen = append(e.seen, string(body))
		e.mu.Unlock()
		return nil
	}})
	t.Cleanup(func() { deps.SetEmitter(nil) })
	return e
}
