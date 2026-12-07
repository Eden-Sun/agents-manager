package deps

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	for _, bad := range []string{"", "127.0.0.1:7788", "ftp://x", "http://"} {
		if _, err := NewEmitter(bad, "s3cret"); err == nil {
			t.Fatalf("upstream %q: want error", bad)
		}
	}
}

func TestP2GroupEnabledIsOffByDefaultAndReadsTheList(t *testing.T) {
	t.Setenv(P2GroupsEnv, "")
	if P2GroupEnabled("drafts") {
		t.Fatal("unset switch must route to Rust")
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
