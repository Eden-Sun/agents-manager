package deps

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
)

func TestEmitPostsKindAndPayloadDirectlyWithSecret(t *testing.T) {
	var got struct {
		method, path, secret, clientAddr, ctype string
		body                                    map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.secret = r.Header.Get(access.GatewaySecretHeader)
		got.clientAddr = r.Header.Get(access.ClientAddrHeader)
		got.ctype = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got.body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	e, err := NewEmitter(srv.URL+"/", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Emit(context.Background(), "bot_read", map[string]any{"bot_id": "b1"}); err != nil {
		t.Fatalf("emit: %v", err)
	}
	if got.method != http.MethodPost || got.path != EmitPath {
		t.Fatalf("got %s %s, want POST %s", got.method, got.path, EmitPath)
	}
	if got.secret != "s3cret" {
		t.Fatalf("secret header = %q", got.secret)
	}
	if got.clientAddr != "" {
		t.Fatalf("direct emit must not carry %s, got %q", access.ClientAddrHeader, got.clientAddr)
	}
	if got.ctype != "application/json" {
		t.Fatalf("content-type = %q", got.ctype)
	}
	if got.body["kind"] != "bot_read" || got.body["payload"].(map[string]any)["bot_id"] != "b1" {
		t.Fatalf("body = %v", got.body)
	}
}

func TestEmitReportsNon204AsError(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusBadRequest} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		e, err := NewEmitter(srv.URL, "s3cret")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Emit(context.Background(), "draft_updated", nil); err == nil {
			t.Fatalf("status %d: want error", status)
		}
		srv.Close()
	}
}

func TestEmitTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	defer close(release)
	e, err := NewEmitter(srv.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	e.Client.Timeout = 50 * time.Millisecond
	if err := e.Emit(context.Background(), "bot_read", nil); err == nil {
		t.Fatal("slow upstream: want timeout error")
	}
}

func TestNewEmitterRefusesMissingSecretOrBadUpstream(t *testing.T) {
	if _, err := NewEmitter("http://127.0.0.1:7788", ""); err == nil {
		t.Fatal("empty secret must be refused")
	}
	for _, bad := range []string{"", "127.0.0.1:7788", "ftp://127.0.0.1:1", "http://", "http://10.0.0.5:7788", "https://example.com", "http://[2001:db8::1]:7788"} {
		if _, err := NewEmitter(bad, "s3cret"); err == nil {
			t.Fatalf("upstream %q: want error", bad)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:7788", "http://localhost:7788", "http://[::1]:7788"} {
		if _, err := NewEmitter(ok, "s3cret"); err != nil {
			t.Fatalf("upstream %q: %v", ok, err)
		}
	}
}

func TestEmitDoesNotFollowRedirectsOrSendTheSecretElsewhere(t *testing.T) {
	var second atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+EmitPath, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	e, err := NewEmitter(first.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Emit(context.Background(), "bot_read", nil); err == nil {
		t.Fatal("redirect must surface as an error, not be followed")
	}
	if n := second.Load(); n != 0 {
		t.Fatalf("redirect target was contacted %d times; the secret must not follow", n)
	}
}

func TestEmitAfterCommitEmitsOnceConfigured(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	e, err := NewEmitter(srv.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	SetEmitter(e)
	defer SetEmitter(nil)
	fn := EmitAfterCommit("draft_updated", map[string]any{"key": "bot:b1"})
	if hits.Load() != 0 {
		t.Fatal("building the action must not emit; only running it after commit does")
	}
	fn()
	if hits.Load() != 1 {
		t.Fatalf("after-commit action hits = %d, want 1", hits.Load())
	}
}

func TestEmitAfterCommitDoesNotPanicWhenUnconfiguredOrFailing(t *testing.T) {
	SetEmitter(nil)
	EmitAfterCommit("bot_read", nil)()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	e, err := NewEmitter(srv.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	SetEmitter(e)
	defer SetEmitter(nil)
	EmitAfterCommit("bot_read", nil)()
}

func TestP2GroupEnabledIsOffByDefaultAndReadsTheList(t *testing.T) {
	t.Setenv(P2GroupsEnv, "")
	if P2GroupEnabled("drafts") {
		t.Fatal("unset switch must route to Rust")
	}
	if P2GroupEnabled("") {
		t.Fatal("empty group name must never be enabled by an unset switch")
	}
	t.Setenv(P2GroupsEnv, " , ,")
	if P2GroupEnabled("") {
		t.Fatal("empty entries must not enable the empty group")
	}
	t.Setenv(P2GroupsEnv, " lineage , drafts,prefs ")
	for _, g := range []string{"lineage", "drafts", "prefs"} {
		if !P2GroupEnabled(g) {
			t.Fatalf("%s should be enabled", g)
		}
	}
	for _, g := range []string{"ledger", "dra", ""} {
		if P2GroupEnabled(g) {
			t.Fatalf("%q should stay on Rust", g)
		}
	}
}
