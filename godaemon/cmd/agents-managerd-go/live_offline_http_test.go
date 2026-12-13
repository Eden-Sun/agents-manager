package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexreset"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type offlineHTTP struct {
	live    ports.APIHTTPPort
	mu      sync.Mutex
	refused []string
}

func (*offlineHTTP) PortMode() ports.Mode { return ports.ModeLive }

func (o *offlineHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	if loopbackHost(req.URL.Hostname()) {
		return o.live.RoundTrip(req)
	}
	o.mu.Lock()
	o.refused = append(o.refused, req.URL.Host)
	o.mu.Unlock()
	return nil, fmt.Errorf("live-mode test refused outbound HTTP to %s", req.URL.Host)
}

func (o *offlineHTTP) Refused() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.refused)
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func keepLiveHTTPOffline(c *core) *offlineHTTP {
	o := &offlineHTTP{live: c.outbound.http}
	c.outbound.http = o
	c.outbound.push = webpush.NewHTTPSender(&http.Client{Transport: o, Timeout: webpush.SendTimeout})
	return o
}

func parkCodexResetLoop(t *testing.T, c *core) {
	for i, l := range c.loops {
		if l.name == codexreset.LoopName {
			c.loops[i].run = func(ctx context.Context) { <-ctx.Done() }
			return
		}
	}
	t.Errorf("loop %q is not wired", codexreset.LoopName)
}

func TestOfflineHTTPRefusesExternalHostsAndKeepsLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	t.Cleanup(srv.Close)
	o := &offlineHTTP{live: apibotcore.NewLiveHTTP()}
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := o.RoundTrip(req)
	if err != nil {
		t.Fatalf("loopback request refused: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("loopback body = %q", body)
	}
	for _, target := range []string{"https://codex-reset.com/api/feed", "http://example.invalid:8080/", "http://10.0.0.1/"} {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := o.RoundTrip(req); err == nil {
			res.Body.Close()
			t.Fatalf("%s was not refused", target)
		}
	}
	if got, want := o.Refused(), []string{"codex-reset.com", "example.invalid:8080", "10.0.0.1"}; !slices.Equal(got, want) {
		t.Fatalf("refused = %v, want %v", got, want)
	}
}

func TestLiveRuntimeTestsKeepHTTPOffline(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var buildsLive, offline bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok {
						buildsLive = buildsLive || id.Name == "newRuntimeSet" || id.Name == "buildCore"
						offline = offline || id.Name == "keepLiveHTTPOffline"
					}
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						offline = offline || isOutboundHTTP(lhs)
					}
				}
				return true
			})
			if buildsLive && !offline {
				t.Errorf("%s: %s builds a runtime without keepLiveHTTPOffline or replacing c.outbound.http, so live loops can reach the internet", fset.Position(fn.Pos()), fn.Name.Name)
			}
		}
	}
}

func isOutboundHTTP(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "http" {
		return false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	return ok && inner.Sel.Name == "outbound"
}
