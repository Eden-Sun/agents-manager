package access

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const (
	tailscale = "100.80.47.75"
	secret    = "gateway-secret-0123456789abcdef"
)

type seen struct {
	hit     bool
	header  http.Header
	gateway Gateway
	has     bool
}

func passthrough(s *seen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hit = true
		s.header = r.Header.Clone()
		s.gateway, s.has = GatewayFrom(r.Context())
		w.WriteHeader(http.StatusOK)
	})
}

type req struct {
	host, peer string
	origin     []string
	enabled    bool
	extra      []string
	secret     string
	header     map[string]string
}

func (c req) state() State {
	if c.enabled {
		return Enabled
	}
	return Disabled
}

func run(t *testing.T, c req) (int, string, *seen) {
	t.Helper()
	s := &seen{}
	o := Options{ExternalState: func() State { return c.state() }, GatewaySecret: c.secret, ExtraHosts: c.extra}
	h := Guard(o)(passthrough(s))
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.Host = c.host
	r.RemoteAddr = c.peer
	for _, v := range c.origin {
		r.Header.Add("Origin", v)
	}
	for k, v := range c.header {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code, rec.Body.String(), s
}

func TestLoopbackRequestsPassWithExternalAccessOff(t *testing.T) {
	for _, host := range []string{"localhost:7791", "127.0.0.1:7791", "[::1]:7791", "LOCALHOST"} {
		code, _, s := run(t, req{host: host, peer: "127.0.0.1:5555"})
		if code != http.StatusOK || !s.hit {
			t.Fatalf("host %q = %d hit=%v", host, code, s.hit)
		}
	}
}

func TestTailscaleHostIsRefusedAsBadOriginWhileExternalAccessIsOff(t *testing.T) {
	code, body, s := run(t, req{host: tailscale + ":7791", peer: "127.0.0.1:5555"})
	if code != http.StatusForbidden || body != `{"error":"bad origin"}` || s.hit {
		t.Fatalf("= %d %q hit=%v", code, body, s.hit)
	}
}

func TestExternalPeerWithLoopbackHostIsRefusedWhileExternalAccessIsOff(t *testing.T) {
	code, body, s := run(t, req{host: "localhost:7791", peer: tailscale + ":5555"})
	if code != http.StatusForbidden || body != `{"error":"external_access_disabled"}` || s.hit {
		t.Fatalf("= %d %q hit=%v", code, body, s.hit)
	}
}

func TestExternalPeerIsRecognizedThroughIPv4MappedIPv6(t *testing.T) {
	code, body, _ := run(t, req{host: "localhost:7791", peer: "[::ffff:" + tailscale + "]:5555"})
	if code != http.StatusForbidden || body != `{"error":"external_access_disabled"}` {
		t.Fatalf("= %d %q", code, body)
	}
	code, _, _ = run(t, req{host: "localhost:7791", peer: "[::ffff:127.0.0.1]:5555"})
	if code != http.StatusOK {
		t.Fatalf("mapped loopback = %d", code)
	}
}

func TestUnparsablePeerFailsClosed(t *testing.T) {
	code, _, s := run(t, req{host: "localhost:7791", peer: "garbage"})
	if code != http.StatusForbidden || s.hit {
		t.Fatalf("= %d hit=%v", code, s.hit)
	}
}

func TestTailscaleAddressPassesOnlyWhileExternalAccessIsOn(t *testing.T) {
	code, _, s := run(t, req{host: tailscale + ":7791", peer: tailscale + ":40000", enabled: true})
	if code != http.StatusOK || !s.hit {
		t.Fatalf("tailscale host on = %d hit=%v", code, s.hit)
	}
	code, _, s = run(t, req{host: "device.tail123.ts.net", peer: tailscale + ":40000", enabled: true})
	if code != http.StatusOK || !s.hit {
		t.Fatalf("ts.net host on = %d hit=%v", code, s.hit)
	}
	code, _, _ = run(t, req{host: "[fd7a:115c:a1e0::1]:7791", peer: "[fd7a:115c:a1e0::1]:40000", enabled: true})
	if code != http.StatusOK {
		t.Fatalf("ipv6 tailscale host on = %d", code)
	}
}

func TestDNSRebindingHostsAreRefusedInBothModes(t *testing.T) {
	for _, host := range []string{"127.0.0.1.evil.example:7791", "192.168.1.5.nip.io", "evil.example", "localhost.attacker.com", "ts.net", "[::1"} {
		for _, enabled := range []bool{false, true} {
			code, body, s := run(t, req{host: host, peer: "127.0.0.1:5555", enabled: enabled})
			if code != http.StatusForbidden || body != `{"error":"bad origin"}` || s.hit {
				t.Fatalf("host %q enabled=%v = %d %q", host, enabled, code, body)
			}
		}
	}
}

func TestLANNameFormsAreAcceptedOnlyWhileExternalAccessIsOn(t *testing.T) {
	for _, host := range []string{"nas", "box.local", "box.home.arpa:7791", "pc.lan", "host.internal", "box.localdomain"} {
		code, _, _ := run(t, req{host: host, peer: "127.0.0.1:5555", enabled: true})
		if code != http.StatusOK {
			t.Fatalf("lan name %q = %d", host, code)
		}
	}
	for _, host := range []string{".local", "box.example", "box.example.com"} {
		code, _, _ := run(t, req{host: host, peer: "127.0.0.1:5555", enabled: true})
		if code != http.StatusForbidden {
			t.Fatalf("host %q should be refused = %d", host, code)
		}
	}
}

func TestOriginMustBeAnHTTPOriginWhoseHostIsAllowed(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		origin  []string
		enabled bool
		want    int
	}{
		{"dev proxy origin with loopback host", "localhost:7791", []string{"http://localhost:5173"}, false, http.StatusOK},
		{"https tailscale origin", tailscale + ":7791", []string{"https://device.tail123.ts.net"}, true, http.StatusOK},
		{"foreign origin", "localhost:7791", []string{"http://evil.example"}, false, http.StatusForbidden},
		{"foreign origin while lan on", "localhost:7791", []string{"http://evil.example"}, true, http.StatusForbidden},
		{"loopback name prefix attack", "localhost:7791", []string{"http://localhost.attacker.com"}, false, http.StatusForbidden},
		{"null origin", "localhost:7791", []string{"null"}, false, http.StatusForbidden},
		{"origin with a path", "localhost:7791", []string{"http://localhost/x"}, false, http.StatusForbidden},
		{"origin with userinfo", "localhost:7791", []string{"http://a@localhost"}, false, http.StatusForbidden},
		{"origin without scheme", "localhost:7791", []string{"localhost:7791"}, false, http.StatusForbidden},
		{"tailscale origin while lan off", tailscale + ":7791", []string{"http://" + tailscale + ":7791"}, false, http.StatusForbidden},
	}
	for _, c := range cases {
		code, _, _ := run(t, req{host: c.host, peer: "127.0.0.1:5555", origin: c.origin, enabled: c.enabled})
		if code != c.want {
			t.Errorf("%s = %d, want %d", c.name, code, c.want)
		}
	}
}

func TestExtraAllowedHostsAreExactAndCaseInsensitive(t *testing.T) {
	code, _, _ := run(t, req{host: "Corp.Example:7791", peer: "127.0.0.1:5555", enabled: true, extra: []string{"corp.example"}})
	if code != http.StatusOK {
		t.Fatalf("listed host = %d", code)
	}
	code, _, _ = run(t, req{host: "sub.corp.example", peer: "127.0.0.1:5555", enabled: true, extra: []string{"corp.example"}})
	if code != http.StatusForbidden {
		t.Fatalf("subdomain of listed host = %d", code)
	}
	code, _, _ = run(t, req{host: "corp.example", peer: "127.0.0.1:5555", enabled: false, extra: []string{"corp.example"}})
	if code != http.StatusForbidden {
		t.Fatalf("extra host while lan off = %d", code)
	}
}

func TestParseHostsSplitsTrimsLowersAndDropsEmpties(t *testing.T) {
	got := ParseHosts(" Corp.Example , ,other.test,")
	if want := []string{"corp.example", "other.test"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseHosts = %v", got)
	}
	if got := ParseHosts(""); len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
}

func TestGatewayHeadersCarryTheRealPeerOnlyWithASecret(t *testing.T) {
	spoof := map[string]string{ClientAddrHeader: "127.0.0.1:1", GatewaySecretHeader: "forged"}
	_, _, s := run(t, req{host: "localhost:7791", peer: tailscale + ":40000", enabled: true, secret: secret, header: spoof})
	if !s.has || s.gateway != (Gateway{Addr: tailscale + ":40000", Secret: secret}) {
		t.Fatalf("gateway = %+v has=%v", s.gateway, s.has)
	}
	if s.header.Get(ClientAddrHeader) != "" || s.header.Get(GatewaySecretHeader) != "" {
		t.Fatalf("spoofed headers reached the handler: %v", s.header)
	}
	_, _, s = run(t, req{host: "localhost:7791", peer: "127.0.0.1:5555", header: spoof})
	if s.has || s.header.Get(ClientAddrHeader) != "" || s.header.Get(GatewaySecretHeader) != "" {
		t.Fatalf("spoofed headers survived without a secret: %v", s.header)
	}
}

func TestAnEmptyHostIsBadOriginAndCountsAsExternal(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		code, body, s := run(t, req{host: "", peer: "127.0.0.1:5555", enabled: enabled})
		if code != http.StatusForbidden || body != `{"error":"bad origin"}` || s.hit {
			t.Fatalf("enabled=%v = %d %q hit=%v", enabled, code, body, s.hit)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r.Host, r.RemoteAddr = "", "127.0.0.1:5555"
	if !external(r) {
		t.Fatal("an empty Host must count as external")
	}
}

func TestAnEmptyHostHeaderOnTheWireIsRefused(t *testing.T) {
	srv := httptest.NewServer(Guard(Options{ExternalState: func() State { return Disabled }})(passthrough(&seen{})))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost:\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(reply), "HTTP/1.1 403") || !strings.HasSuffix(string(reply), `{"error":"bad origin"}`) {
		t.Fatalf("%s", reply)
	}
}
