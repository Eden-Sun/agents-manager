package preview

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
)

type denyAllAccess struct{ next atomic.Int32 }

func (a *denyAllAccess) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.next.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "external_access_disabled"})
	})
}

func (a *denyAllAccess) Lease(*http.Request) <-chan struct{} { return nil }

func TestTheProxyRefusesTheEnterAndDataPathsWhenExternalAccessIsOff(t *testing.T) {
	up := echoUpstream(t)
	ft := &fakeTunnel{upstream: up}
	deny := &denyAllAccess{}
	p, err := NewProxy(ft, deny)
	if err != nil {
		t.Fatal(err)
	}
	tu := openTunnel(t, p, "b1", 5173)
	tok := p.issue("b1", tu.ID, "http://127.0.0.1:7788", false)

	enter := send(p, enterReq(tok))
	if enter.StatusCode != http.StatusForbidden || enter.Header.Get("Set-Cookie") != "" {
		t.Fatalf("enter behind a denying guard = %d cookie %q", enter.StatusCode, enter.Header.Get("Set-Cookie"))
	}
	if _, ok := p.Tunnel("b1"); !ok {
		t.Fatal("the tunnel record vanished under the guard")
	}
	cookie := &http.Request{Header: http.Header{}}
	cookie.Header.Set("Cookie", CookieName+"=whatever")
	cookie.Method = http.MethodGet
	cookie.URL = enterReq("").URL
	data := send(p, cookie)
	if data.StatusCode != http.StatusForbidden {
		t.Fatalf("data path behind a denying guard = %d", data.StatusCode)
	}
	if deny.next.Load() != 2 {
		t.Fatalf("guard saw %d requests, want both refused at the guard", deny.next.Load())
	}
}

func TestLocalProbeNeverDialsBeyondLoopback(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	e := localEnv(newFakeHerdr())
	if e.PortListening(context.Background(), port) {
		t.Fatal("a port listening only on a non-loopback address counted as a local preview")
	}
}
