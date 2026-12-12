//go:build unix

package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/remoterollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func startRemoteE2ESSHD(t *testing.T) (sshCfg, sshBin string) {
	t.Helper()
	for _, bin := range []string{"/usr/sbin/sshd", "ssh", "ssh-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	dir := t.TempDir()
	for _, k := range []string{"host", "user"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, k)).CombinedOutput(); err != nil {
			t.Skipf("ssh-keygen: %v %s", err, out)
		}
	}
	keys, err := os.ReadFile(filepath.Join(dir, "user.pub"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "authorized_keys"), keys, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	sshdCfg := filepath.Join(dir, "sshd_config")
	body := "Port " + strconv.Itoa(port) + "\nListenAddress 127.0.0.1\nHostKey " + dir + "/host\nAuthorizedKeysFile " + dir + "/authorized_keys\nStrictModes no\nUsePAM no\nPasswordAuthentication no\nPidFile " + dir + "/sshd.pid\n"
	if err := os.WriteFile(sshdCfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	d := exec.Command("/usr/sbin/sshd", "-D", "-e", "-f", sshdCfg)
	if err := d.Start(); err != nil {
		t.Skipf("sshd: %v", err)
	}
	t.Cleanup(func() {
		_ = d.Process.Kill()
		_ = d.Wait()
	})
	sshCfg = filepath.Join(dir, "ssh_config")
	cfg := "Host t\n HostName 127.0.0.1\n Port " + strconv.Itoa(port) + "\n IdentityFile " + dir + "/user\n IdentitiesOnly yes\n UserKnownHostsFile /dev/null\n StrictHostKeyChecking no\n LogLevel ERROR\n"
	if err := os.WriteFile(sshCfg, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if exec.Command("ssh", "-F", sshCfg, "-o", "BatchMode=yes", "t", "true").Run() == nil {
			break
		}
		if time.Now().After(end) {
			t.Skip("private sshd did not accept a login")
		}
	}
	sshBin = filepath.Join(dir, "ssh-wrap")
	if err := os.WriteFile(sshBin, []byte("#!/bin/sh\nexec ssh -F "+sshCfg+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return sshCfg, sshBin
}

func liveRemoteE2EPort(t *testing.T, sshBin string) *hostexec.Port {
	t.Helper()
	return hostexec.New(hostexec.Config{
		SSHBinary: sshBin,
		Resolve: func(h ports.HostID) (hostexec.HostEntry, bool) {
			return hostexec.HostEntry{Generation: 7, Cfg: hosts.HostCfg{Name: "remote-a", SSH: "t"}}, h == "remote-a"
		},
	})
}

type shortSettingsUpload struct{ admin.Transport }

func (s shortSettingsUpload) Exec(ctx context.Context, fence ports.HostFence, script string, data []byte, timeout time.Duration) ([]byte, error) {
	if len(data) > 0 && data[0] == '{' {
		data = data[:1]
	}
	return s.Transport.Exec(ctx, fence, script, data, timeout)
}

func TestLiveRemoteE2EWritesSettingsOverRealSSH(t *testing.T) {
	_, sshBin := startRemoteE2ESSHD(t)
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	c.share.conns.Auth = remotePrivAuth{}
	c.share.conns.IO = admin.SSHTransport{Port: liveRemoteE2EPort(t, sshBin)}
	c.share.conns.Links = remotePrivLinks{}
	write := c.lcRun.peers.WriteRemotePrivateFile
	if write == nil {
		t.Fatal("WriteRemotePrivateFile is unset in live")
	}
	dir := filepath.Join(t.TempDir(), "bots", "b1")
	data := []byte("{\"model\":\"claude-test\",\"token\":\"never-in-argv\"}")
	fence := ports.HostFence{HostID: "remote-a", Generation: 7}
	if err := write(context.Background(), fence, dir, "claude-settings.json", data); err != nil {
		t.Fatalf("remote settings write: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "claude-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("remote file = %q, want %q", got, data)
	}
	st, err := os.Stat(filepath.Join(dir, "claude-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("remote file mode = %v, want 0600", st.Mode().Perm())
	}
	c.share.conns.IO = shortSettingsUpload{c.share.conns.IO}
	if err := write(context.Background(), fence, dir, "claude-settings.json", []byte("{}\n")); err == nil {
		t.Fatal("accepted a short upload")
	}
	got, err = os.ReadFile(filepath.Join(dir, "claude-settings.json"))
	if err != nil || string(got) != string(data) {
		t.Fatal("a short upload damaged the old settings")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("failed upload left staging files")
	}

}

func TestLiveRemoteE2EDirectoryProbeAndRolloutReadOverRealSSH(t *testing.T) {
	_, sshBin := startRemoteE2ESSHD(t)
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	c.share.conns.Auth = remotePrivAuth{}
	c.share.conns.IO = admin.SSHTransport{Port: liveRemoteE2EPort(t, sshBin)}
	c.share.conns.Links = remotePrivLinks{}
	project := t.TempDir()
	isDir, home, err := remoteDirProber{c}.ProbeRemoteDir(context.Background(), "remote-a", project)
	if err != nil {
		t.Fatal(err)
	}
	if !isDir || home == "" {
		t.Fatalf("probe = (%v, %q), want an existing dir and a home", isDir, home)
	}
	codexHome := t.TempDir()
	day := filepath.Join(codexHome, "sessions", "2026", "12", "12")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(day, "rollout-2026-12-12T00-00-00-sess-e2e.jsonl"), []byte("{\"type\":\"event\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	port := liveRemoteE2EPort(t, sshBin)
	out, err := port.Exec(context.Background(), ports.HostFence{HostID: "remote-a", Generation: 7}, remoterollout.DeltaScript(codexHome, "sess-e2e", 0, 1<<20), nil)
	if err != nil {
		t.Fatal(err)
	}
	rollout, ok := remoterollout.ParseDelta(out.Stdout)
	if !ok || !strings.Contains(rollout.Text, "event") {
		t.Fatalf("rollout delta not read over ssh: ok=%v out=%q", ok, out.Stdout)
	}
}
