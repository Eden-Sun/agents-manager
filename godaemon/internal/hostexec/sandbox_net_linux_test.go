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
	"syscall"
	"testing"
	"time"
)

const (
	netHarnessEnv   = "HOSTEXEC_NET_HARNESS"
	harnessHostAddr = "10.0.2.9"
	harnessOutbound = "203.0.113.9"
	netMarker       = "synthetic-host-reply"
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

func aliases(t *testing.T, cidr string) []string {
	t.Helper()
	_, ipn, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatal(err)
	}
	return []string{slirpAlias(ipn, 2), slirpAlias(ipn, 3), slirpAlias(ipn, 77)}
}

func hostRange(t *testing.T) string {
	t.Helper()
	n := newSandboxNet()
	if n == nil {
		return slirpRanges[0]
	}
	defer n.stop()
	return n.cidr.String()
}

func gone(pid int) bool {
	for range 40 {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil || strings.Contains(string(stat), ") Z ") {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func helperPid(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Sscan(string(data), &pid); err != nil || pid < 2 {
		t.Fatalf("pid file %s: %q", path, data)
	}
	return pid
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
		got, tap := probeTargets(t, p, port, append([]string{"127.0.0.1", "localhost"}, aliases(t, hostRange(t))...)...)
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

func TestSlirpCommandKeepsEveryMandatoryFlag(t *testing.T) {
	_, cidr, _ := net.ParseCIDR("10.215.37.0/24")
	got := slirpCommand(cidr)
	want := []string{
		"--user=/proc/self/fd/4", "--preserve-credentials", slirpPath,
		"--configure", "--disable-host-loopback", "--disable-dns", "--enable-sandbox", "--enable-seccomp",
		"--cidr=10.215.37.0/24", "--ready-fd=5", "--exit-fd=6", "--netns-type=path", "/proc/self/fd/3", "tap0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("slirp4netns command changed:\n%q\nwant:\n%q", got, want)
	}
	for _, arg := range got {
		if arg == "-6" || arg == "--enable-ipv6" || strings.HasPrefix(arg, "--outbound-addr") {
			t.Fatalf("slirp4netns must not be given %s", arg)
		}
	}
}

func TestSandboxSetupFailureStopsTheHelperAndRunsWithoutNetwork(t *testing.T) {
	p := New(Config{})
	requireBwrap(t, p)
	if n := newSandboxNet(); n == nil {
		t.Skip("slirp4netns, nsenter or ip is not installed")
	} else {
		n.stop()
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "slirp4netns")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %[1]s/args
echo $$ > %[1]s/pid
/usr/bin/setsid /usr/bin/sleep 300 &
echo $! > %[1]s/stray
/usr/bin/sleep 300 &
echo $! > %[1]s/child
printf 1 >&5
exec /usr/bin/sleep 300
`, dir)
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if data, err := os.ReadFile(filepath.Join(dir, "stray")); err == nil {
			var pid int
			if _, err := fmt.Sscan(string(data), &pid); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	swap(t, &slirpPath, fake)
	swap(t, &ipPaths, []string{"/usr/bin/false"})
	port := markerListener(t, "127.0.0.1:0")

	start := time.Now()
	got, tap := probeTargets(t, p, port, "127.0.0.1")
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("a helper child holding the output pipe delayed the command by %v", elapsed)
	}
	if tap || got["127.0.0.1"] != "" {
		t.Fatalf("failed setup left a network behind: tap=%v %v", tap, got)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatalf("the helper was not started through the production command: %v", err)
	}
	for _, flag := range []string{"--disable-host-loopback", "--disable-dns", "--enable-sandbox", "--enable-seccomp", "--configure"} {
		if !strings.Contains("\n"+string(args), "\n"+flag+"\n") {
			t.Fatalf("helper started without %s:\n%s", flag, args)
		}
	}
	if !strings.Contains(string(args), "\n--cidr="+hostRange(t)+"\n") {
		t.Fatalf("helper started without the chosen range:\n%s", args)
	}
	for _, name := range []string{"pid", "child"} {
		if pid := helperPid(t, filepath.Join(dir, name)); !gone(pid) {
			t.Fatalf("helper process %s (%d) survived a failed setup", name, pid)
		}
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
		{"addr", "add", harnessHostAddr + "/24", "dev", "lo"},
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

	if got := hostRange(t); got != slirpRanges[1] {
		t.Fatalf("a host address inside %s did not move the sandbox range: %s", slirpRanges[0], got)
	}
	blocked := append([]string{"127.0.0.1", harnessHostAddr}, aliases(t, slirpRanges[1])...)
	got, tap := probeTargets(t, p, port, append(blocked, harnessOutbound)...)
	if !tap {
		t.Fatal("sandbox has no tap device")
	}
	for _, target := range blocked {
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

	bound := fmt.Sprintf(`command -v python3 >/dev/null || { echo nopython; exit 0; }; python3 -c '
import socket, sys
for t in sys.argv[2:]:
    s = socket.socket(); s.settimeout(2)
    try:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b"tap0")
        s.connect((t, int(sys.argv[1]))); print(t + "=" + s.recv(64).decode().strip())
    except OSError as e:
        print(t + "=")
' %s %s`, port, strings.Join(blocked[1:], " "))
	res, err = p.ExecSandboxed(context.Background(), sandboxSpec(t, t.TempDir(), bound, 30*time.Second, 4096))
	if err != nil || strings.Contains(res.Stdout, netMarker) || (res.Stdout != "nopython\n" && strings.Count(res.Stdout, "=\n") != len(blocked)-1) {
		t.Fatalf("a socket bound to the tap device reached the host: %+v, %v", res, err)
	}
	fmt.Println("HARNESS_OK")
}

func TestBlockedRoutesCoverEveryHostIPv4OnceAndSkipLoopback(t *testing.T) {
	addrs := []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("192.0.2.10"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("192.0.2.10"), Mask: net.CIDRMask(32, 32)},
		&net.IPNet{IP: net.ParseIP("10.215.37.2"), Mask: net.CIDRMask(32, 32)},
		&net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPAddr{IP: net.ParseIP("192.0.2.99")},
	}
	_, cidr, _ := net.ParseCIDR("10.215.37.0/24")
	want := "route add unreachable 10.215.37.2/32\nroute add unreachable 10.215.37.3/32\nroute add unreachable 192.0.2.10/32\n"
	if got := blockedRoutes(cidr, addrs); got != want {
		t.Fatalf("routes:\n%s\nwant:\n%s", got, want)
	}
}

func TestSlirpRangeAvoidsHostNetworksAndResolvers(t *testing.T) {
	candidates := []string{"10.0.2.0/24", "10.215.37.0/24", "172.29.241.0/24"}
	ifaddr := func(cidr string) net.Addr {
		ip, ipn, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		return &net.IPNet{IP: ip, Mask: ipn.Mask}
	}
	cases := []struct {
		name        string
		addrs       []net.Addr
		nameservers []net.IP
		want        string
	}{
		{"nothing in the way", []net.Addr{ifaddr("192.0.2.10/24")}, nil, "10.0.2.0/24"},
		{"host interface inside the range", []net.Addr{ifaddr("10.0.2.15/24")}, nil, "10.215.37.0/24"},
		{"host network contains the range", []net.Addr{ifaddr("10.0.0.5/16")}, nil, "10.215.37.0/24"},
		{"resolver inside the range", []net.Addr{ifaddr("192.0.2.10/24")}, []net.IP{net.ParseIP("10.0.2.3")}, "10.215.37.0/24"},
		{"first two taken", []net.Addr{ifaddr("10.0.0.5/8")}, nil, "172.29.241.0/24"},
		{"all taken", []net.Addr{ifaddr("10.0.0.5/8"), ifaddr("172.29.241.1/32")}, nil, ""},
	}
	for _, c := range cases {
		got := ""
		if cidr := pickSlirpRange(candidates, c.addrs, c.nameservers); cidr != nil {
			got = cidr.String()
		}
		if got != c.want {
			t.Errorf("%s: range %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSandboxResolvKeepsReachableIPv4NameserversWithSearchAndOptions(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub")
	upstream := filepath.Join(dir, "upstream")
	if err := os.WriteFile(stub, []byte("# stub\nnameserver 127.0.0.53\noptions edns0 trust-ad\nsearch stub.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upstream, []byte("nameserver 192.0.2.53\nnameserver 2001:db8::53\nnameserver 0.0.0.0\nnameserver 192.0.2.54 # second\nsearch  example.test   corp.test\noptions ndots:2\nsortlist 192.0.2.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, servers := sandboxResolv([]string{filepath.Join(dir, "absent"), stub, upstream})
	if text != "nameserver 192.0.2.53\nnameserver 192.0.2.54\nsearch example.test corp.test\noptions ndots:2\n" {
		t.Fatalf("resolv.conf = %q", text)
	}
	if len(servers) != 2 || servers[0].String() != "192.0.2.53" || servers[1].String() != "192.0.2.54" {
		t.Fatalf("nameservers = %v", servers)
	}
	if text, servers := sandboxResolv([]string{stub}); text != "" || servers != nil {
		t.Fatalf("loopback-only resolver produced %q %v", text, servers)
	}
}
