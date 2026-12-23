//go:build linux

package hostexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const sandboxNetSetup = 5 * time.Second

var (
	slirpPath   = "/usr/bin/slirp4netns"
	nsenterPath = "/usr/bin/nsenter"
	ipPaths     = []string{"/usr/sbin/ip", "/usr/bin/ip", "/sbin/ip", "/bin/ip"}
	resolvPaths = []string{"/etc/resolv.conf", "/run/systemd/resolve/resolv.conf"}
	slirpRanges = []string{"10.0.2.0/24", "10.215.37.0/24", "172.29.241.0/24", "192.168.223.0/24"}

	sandboxNetMissing sync.Once
)

type sandboxNet struct {
	ip     string
	addrs  []net.Addr
	cidr   *net.IPNet
	resolv *os.File
	info   *os.File
	infoW  *os.File
	gate   *os.File
	gateR  *os.File
	slirp  *exec.Cmd
	exit   *os.File
}

func executable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

func newSandboxNet() *sandboxNet {
	n := &sandboxNet{}
	for _, path := range ipPaths {
		if executable(path) {
			n.ip = path
			break
		}
	}
	if n.ip == "" || !executable(slirpPath) || !executable(nsenterPath) {
		sandboxNetMissing.Do(func() {
			slog.Warn("sandbox network tools missing; isolated commands run without network", "needs", "slirp4netns, nsenter, ip")
		})
		return nil
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		slog.Warn("sandbox network: host addresses unreadable; this command runs without network", "error", err)
		return nil
	}
	resolv, nameservers := sandboxResolv(resolvPaths)
	n.addrs, n.cidr = addrs, pickSlirpRange(slirpRanges, addrs, nameservers)
	if n.cidr == nil {
		slog.Warn("sandbox network: every candidate range collides with a host address or resolver; this command runs without network")
		return nil
	}
	resolvR, resolvW, err := os.Pipe()
	if err != nil {
		return nil
	}
	_, _ = resolvW.WriteString(resolv)
	_ = resolvW.Close()
	infoR, infoW, err := os.Pipe()
	if err != nil {
		closeAll(resolvR)
		return nil
	}
	gateR, gateW, err := os.Pipe()
	if err != nil {
		closeAll(resolvR, infoR, infoW)
		return nil
	}
	n.resolv, n.info, n.infoW, n.gate, n.gateR = resolvR, infoR, infoW, gateW, gateR
	return n
}

func sandboxResolv(paths []string) (string, []net.IP) {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var b strings.Builder
		var nameservers []net.IP
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			switch f[0] {
			case "nameserver":
				ip := net.ParseIP(f[1]).To4()
				if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
					continue
				}
				nameservers = append(nameservers, ip)
				b.WriteString("nameserver " + ip.String() + "\n")
			case "search", "domain", "options":
				b.WriteString(strings.Join(f, " ") + "\n")
			}
		}
		if len(nameservers) > 0 {
			return b.String(), nameservers
		}
	}
	return "", nil
}

func pickSlirpRange(candidates []string, addrs []net.Addr, nameservers []net.IP) *net.IPNet {
next:
	for _, candidate := range candidates {
		_, cidr, err := net.ParseCIDR(candidate)
		if err != nil {
			continue
		}
		for _, ip := range nameservers {
			if cidr.Contains(ip) {
				continue next
			}
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && (cidr.Contains(ipn.IP) || ipn.Contains(cidr.IP)) {
				continue next
			}
		}
		return cidr
	}
	return nil
}

func slirpAlias(cidr *net.IPNet, host byte) string {
	ip := append(net.IP(nil), cidr.IP.To4()...)
	ip[3] = host
	return ip.String()
}

func slirpCommand(cidr *net.IPNet) []string {
	return []string{
		"--user=/proc/self/fd/4", "--preserve-credentials", slirpPath,
		"--configure", "--disable-host-loopback", "--disable-dns", "--enable-sandbox", "--enable-seccomp",
		"--cidr=" + cidr.String(), "--ready-fd=5", "--exit-fd=6", "--netns-type=path", "/proc/self/fd/3", "tap0",
	}
}

func blockedRoutes(cidr *net.IPNet, addrs []net.Addr) string {
	seen := map[string]bool{}
	var b strings.Builder
	add := func(ip string) {
		if !seen[ip] {
			seen[ip] = true
			b.WriteString("route add unreachable " + ip + "/32\n")
		}
	}
	add(slirpAlias(cidr, 2))
	add(slirpAlias(cidr, 3))
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip := ipn.IP.To4(); ip != nil && !ip.IsLoopback() {
			add(ip.String())
		}
	}
	return b.String()
}

func (n *sandboxNet) bwrapArgs() []string {
	if n == nil {
		return nil
	}
	return []string{"--ro-bind-data", "4", "/etc/resolv.conf", "--info-fd", "5", "--block-fd", "6"}
}

func (n *sandboxNet) childFiles() []*os.File {
	if n == nil {
		return nil
	}
	return []*os.File{n.resolv, n.infoW, n.gateR}
}

func (n *sandboxNet) started() {
	if n != nil {
		closeAll(n.resolv, n.infoW, n.gateR)
	}
}

func (n *sandboxNet) open(ctx context.Context) {
	if n == nil {
		return
	}
	if err := n.attach(ctx); err != nil {
		n.stop()
		slog.Warn("sandbox network setup failed; this command runs without network", "error", err)
	}
	_ = n.gate.Close()
}

func (n *sandboxNet) attach(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, sandboxNetSetup)
	defer cancel()
	deadline, _ := ctx.Deadline()

	var info struct {
		Pid int `json:"child-pid"`
	}
	_ = n.info.SetReadDeadline(deadline)
	if err := json.NewDecoder(n.info).Decode(&info); err != nil {
		return fmt.Errorf("sandbox pid: %w", err)
	}
	netns, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", info.Pid))
	if err != nil {
		return err
	}
	defer netns.Close()
	var own, target unix.Stat_t
	if err := unix.Stat("/proc/self/ns/net", &own); err != nil {
		return err
	}
	if err := unix.Fstat(int(netns.Fd()), &target); err != nil {
		return err
	}
	if own.Dev == target.Dev && own.Ino == target.Ino {
		return errors.New("sandbox process is in the host network namespace")
	}
	ufd, err := unix.IoctlRetInt(int(netns.Fd()), unix.NS_GET_USERNS)
	if err != nil {
		return fmt.Errorf("owning user namespace: %w", err)
	}
	userns := os.NewFile(uintptr(ufd), "userns")
	defer userns.Close()

	readyR, readyW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer readyR.Close()
	exitR, exitW, err := os.Pipe()
	if err != nil {
		closeAll(readyW)
		return err
	}
	slirp := exec.Command(nsenterPath, slirpCommand(n.cidr)...)
	slirp.Env = []string{}
	said := &sandboxCap{limit: 2048}
	slirp.Stdout, slirp.Stderr = said, said
	slirp.ExtraFiles = []*os.File{netns, userns, readyW, exitR}
	slirp.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	slirp.WaitDelay = time.Second
	err = slirp.Start()
	closeAll(readyW, exitR)
	if err != nil {
		closeAll(exitW)
		return err
	}
	n.slirp, n.exit = slirp, exitW
	_ = readyR.SetReadDeadline(deadline)
	if _, err := io.ReadFull(readyR, make([]byte, 1)); err != nil {
		out, _ := said.snapshot()
		return fmt.Errorf("slirp4netns not ready: %w: %s", err, strings.TrimSpace(string(out)))
	}

	routes := exec.CommandContext(ctx, nsenterPath,
		"--user=/proc/self/fd/4", "--net=/proc/self/fd/3", "--preserve-credentials", n.ip, "-batch", "-")
	routes.Env = []string{}
	routes.ExtraFiles = []*os.File{netns, userns}
	routes.Stdin = strings.NewReader(blockedRoutes(n.cidr, n.addrs))
	routes.WaitDelay = time.Second
	if out, err := routes.CombinedOutput(); err != nil {
		return fmt.Errorf("host address routes: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (n *sandboxNet) stop() {
	if n == nil {
		return
	}
	if n.slirp != nil {
		_ = n.exit.Close()
		_ = syscall.Kill(-n.slirp.Process.Pid, syscall.SIGKILL)
		_ = n.slirp.Wait()
		n.slirp = nil
	}
	closeAll(n.resolv, n.infoW, n.gateR, n.info, n.gate)
}
