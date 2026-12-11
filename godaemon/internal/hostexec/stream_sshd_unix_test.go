//go:build unix

package hostexec

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func startPrivateSSHD(t *testing.T) (cfg string) {
	t.Helper()
	sshd := "/usr/sbin/sshd"
	for _, bin := range []string{sshd, "ssh", "ssh-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "agmcm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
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
	if err := os.WriteFile(sshdCfg, []byte("Port "+strconv.Itoa(port)+"\nListenAddress 127.0.0.1\nHostKey "+dir+"/host\nAuthorizedKeysFile "+dir+"/authorized_keys\nStrictModes no\nUsePAM no\nPasswordAuthentication no\nPidFile none\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := exec.Command(sshd, "-D", "-e", "-f", sshdCfg)
	var log bytes.Buffer
	d.Stderr = &log
	if err := d.Start(); err != nil {
		t.Skipf("sshd: %v", err)
	}
	t.Cleanup(func() {
		_ = d.Process.Kill()
		_ = d.Wait()
	})
	cfg = filepath.Join(dir, "ssh_config")
	if err := os.WriteFile(cfg, []byte("Host t\n HostName 127.0.0.1\n Port "+strconv.Itoa(port)+"\n IdentityFile "+dir+"/user\n IdentitiesOnly yes\n UserKnownHostsFile /dev/null\n StrictHostKeyChecking no\n LogLevel ERROR\n ControlMaster auto\n ControlPath "+dir+"/cm-%C\n ControlPersist yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if exec.Command("ssh", "-F", cfg, "-o", "BatchMode=yes", "-o", "ControlMaster=no", "-o", "ControlPath=none", "t", "true").Run() == nil {
			break
		}
		if time.Now().After(end) {
			t.Skipf("private sshd did not accept a login: %s", log.String())
		}
	}
	if out, err := exec.Command("ssh", "-F", cfg, "-o", "BatchMode=yes", "-f", "-N", "t").CombinedOutput(); err != nil {
		t.Fatalf("start ControlMaster: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("ssh", "-F", cfg, "-O", "exit", "t").Run() })
	if out, err := exec.Command("ssh", "-F", cfg, "-O", "check", "t").CombinedOutput(); err != nil {
		t.Fatalf("ControlMaster not running: %v %s", err, out)
	}
	return cfg
}

func TestStreamCancelStopsTheRemoteEvenWhenTheHostHasAControlMaster(t *testing.T) {
	cfg := startPrivateSSHD(t)
	t.Setenv("SSH_CFG", cfg)
	h := newHarness(t, writeFakeSSH(t, "#!/bin/sh\nexec ssh -F \"$SSH_CFG\" \"$@\"\n"), func(c *Config) {
		c.Resolve = func(host ports.HostID) (HostEntry, bool) {
			return HostEntry{Generation: 7, Cfg: hosts.HostCfg{Name: "gpu", SSH: "t"}}, host == "gpu"
		}
	})
	dir := t.TempDir()
	pidFile, marker := filepath.Join(dir, "pid"), filepath.Join(dir, "marker")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
		}
	}()
	_, err := h.p.Stream(ctx, gpuFence(), "echo $$ > "+hosts.SHQuote(pidFile)+"; sleep 3; touch "+hosts.SHQuote(marker)+"; cat >/dev/null", bytes.Repeat([]byte{7}, 16<<20))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	pid := readPid(t, pidFile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitDead(t, pid)
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the remote kept running after cancel over a shared connection: %v", err)
	}
}
