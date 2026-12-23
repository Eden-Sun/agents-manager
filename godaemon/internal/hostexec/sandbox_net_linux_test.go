//go:build linux

package hostexec

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	netHarnessEnv   = "HOSTEXEC_NET_HARNESS"
	harnessHostAddr = "198.51.100.7"
	harnessOutbound = "203.0.113.9"
	netMarker       = "synthetic-host-reply"
	slirpOther      = "10.0.2.77"
)

func markerListener(t *testing.T, addr string) string {
	t.Helper()
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(netMarker + "\n"))
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

func dial(port string, targets ...string) string {
	return fmt.Sprintf(`for t in %s; do echo "$t=$(timeout 3 cat </dev/tcp/$t/%s 2>/dev/null)"; done; grep -c tap0 /proc/net/dev`,
		strings.Join(targets, " "), port)
}

func probeTargets(t *testing.T, p *Port, port string, targets ...string) (map[string]string, bool) {
	t.Helper()
	res, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, t.TempDir(), dial(port, targets...), 30*time.Second, 4096))
	if err != nil {
		t.Fatalf("sandbox probe: %+v, %v", res, err)
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	got := map[string]string{}
	for _, line := range lines[:len(lines)-1] {
		k, v, _ := strings.Cut(line, "=")
		got[k] = v
	}
	return got, lines[len(lines)-1] != "0"
}

func swap[T any](t *testing.T, target *T, value T) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

func TestSandboxCannotReachAListenerOnTheHostLoopback(t *testing.T) {
	p := New(Config{})
	requireBwrap(t, p)
	port := markerListener(t, "127.0.0.1:0")
	if c, err := net.DialTimeout("tcp4", "127.0.0.1:"+port, time.Second); err != nil {
		t.Fatalf("the listener is not reachable from the host itself: %v", err)
	} else {
		c.Close()
	}
	check := func(name string) bool {
		got, tap := probeTargets(t, p, port, "127.0.0.1", "localhost", slirpGateway, slirpDNSAlias, slirpOther)
		for target, body := range got {
			if body != "" {
				t.Fatalf("%s: sandbox reached the host listener through %s: %q", name, target, body)
			}
		}
		if len(got) != 5 {
			t.Fatalf("%s: probe output incomplete: %v", name, got)
		}
		return tap
	}
	tap := check("default")
	if _, err := os.Stat("/dev/net/tun"); err == nil && newSandboxNet() != nil && !tap {
		t.Fatal("slirp4netns, nsenter, ip and a tun device are all present, yet the sandbox got no network")
	}

	swap(t, &slirpPath, filepath.Join(t.TempDir(), "absent"))
	if check("slirp4netns missing") {
		t.Fatal("a sandbox without slirp4netns still has a tap device")
	}
	swap(t, &slirpPath, "/usr/bin/slirp4netns")
	swap(t, &ipPaths, []string{"/usr/bin/false"})
	if check("route setup failed") {
		t.Fatal("a sandbox whose host-address routes failed kept its tap device")
	}
}

func TestSandboxBlocksHostAddressesButKeepsOutbound(t *testing.T) {
	if os.Getenv(netHarnessEnv) != "" {
		t.Skip("runs as the outer test")
	}
	p := New(Config{})
	requireBwrap(t, p)
	if n := newSandboxNet(); n == nil {
		t.Skip("slirp4netns, nsenter or ip is not installed")
	} else {
		n.stop()
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		t.Skipf("no tun device here, slirp4netns cannot attach: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bwrapPath, "--unshare-user", "--uid", "0", "--gid", "0", "--unshare-net", "--cap-add", "ALL",
		"--dev-bind", "/", "/", "--", self, "-test.run=^TestSandboxNetHarness$", "-test.v")
	cmd.Env = append(os.Environ(), netHarnessEnv+"=1")
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "HARNESS_SKIP") {
		t.Skipf("no private network namespace with addresses here: %s", out)
	}
	if err != nil || !strings.Contains(string(out), "HARNESS_OK") {
		t.Fatalf("harness: %v\n%s", err, out)
	}
}

func TestSandboxNetHarness(t *testing.T) {
	if os.Getenv(netHarnessEnv) == "" {
		t.Skip("helper for TestSandboxBlocksHostAddressesButKeepsOutbound")
	}
	n := newSandboxNet()
	if n == nil {
		t.Fatal("network tools vanished inside the harness")
	}
	n.stop()
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", harnessHostAddr + "/32", "dev", "lo"},
		{"route", "add", "local", "203.0.113.0/24", "dev", "lo"},
	} {
		if out, err := exec.Command(n.ip, args...).CombinedOutput(); err != nil {
			fmt.Printf("HARNESS_SKIP ip %v: %v %s\n", args, err, out)
			return
		}
	}
	p := New(Config{})
	port := markerListener(t, "0.0.0.0:0")
	for _, target := range []string{"127.0.0.1", harnessHostAddr, harnessOutbound} {
		c, err := net.DialTimeout("tcp4", net.JoinHostPort(target, port), time.Second)
		if err != nil {
			t.Fatalf("harness host cannot reach its own listener at %s: %v", target, err)
		}
		c.Close()
	}

	got, tap := probeTargets(t, p, port, "127.0.0.1", slirpGateway, slirpDNSAlias, slirpOther, harnessHostAddr, harnessOutbound)
	if !tap {
		t.Fatal("sandbox has no tap device")
	}
	for _, target := range []string{"127.0.0.1", slirpGateway, slirpDNSAlias, slirpOther, harnessHostAddr} {
		if got[target] != "" {
			t.Fatalf("sandbox reached the host listener through %s: %q", target, got[target])
		}
	}
	if got[harnessOutbound] != netMarker {
		t.Fatalf("outbound request to a non-host address failed: %v", got)
	}

	undo := fmt.Sprintf("%s route del unreachable %s/32; %s route flush table main; ", n.ip, harnessHostAddr, n.ip)
	res, err := p.ExecSandboxed(context.Background(), sandboxSpec(t, t.TempDir(), undo+dial(port, harnessHostAddr), 30*time.Second, 4096))
	if err != nil || strings.Contains(res.Stdout, netMarker) {
		t.Fatalf("the sandboxed command removed its own host-address route: %+v, %v", res, err)
	}
	fmt.Println("HARNESS_OK")
}

func TestBlockedRoutesCoverEveryHostIPv4OnceAndSkipLoopback(t *testing.T) {
	addrs := []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("192.0.2.10"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("192.0.2.10"), Mask: net.CIDRMask(32, 32)},
		&net.IPNet{IP: net.ParseIP("10.0.2.2"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPAddr{IP: net.ParseIP("192.0.2.99")},
	}
	want := "route add unreachable 10.0.2.2/32\nroute add unreachable 10.0.2.3/32\nroute add unreachable 192.0.2.10/32\n"
	if got := blockedRoutes(addrs); got != want {
		t.Fatalf("routes:\n%s\nwant:\n%s", got, want)
	}
}

func TestSandboxResolvKeepsOnlyReachableIPv4Nameservers(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub")
	upstream := filepath.Join(dir, "upstream")
	if err := os.WriteFile(stub, []byte("# stub\nnameserver 127.0.0.53\noptions edns0\nsearch example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upstream, []byte("nameserver 192.0.2.53\nnameserver 2001:db8::53\nnameserver 0.0.0.0\nnameserver 192.0.2.54 # second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sandboxResolv([]string{filepath.Join(dir, "absent"), stub, upstream}); got != "nameserver 192.0.2.53\nnameserver 192.0.2.54\n" {
		t.Fatalf("resolv.conf = %q", got)
	}
	if got := sandboxResolv([]string{stub}); got != "" {
		t.Fatalf("loopback-only resolver produced %q", got)
	}
}
