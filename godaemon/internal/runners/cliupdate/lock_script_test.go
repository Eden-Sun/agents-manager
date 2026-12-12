//go:build unix

package cliupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type lockExec struct {
	ports.HostExecPort
	onStart func(pid int)
}

func (l lockExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Start(); err != nil {
		return ports.ExecResult{}, err
	}
	if l.onStart != nil {
		l.onStart(c.Process.Pid)
	}
	err := c.Wait()
	res := ports.ExecResult{Stdout: out.String(), Stderr: errs.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		return res, err
	}
	return res, ctx.Err()
}

func lockRunner(onStart func(int)) *Real {
	return &Real{exec: lockExec{onStart: onStart}, hosts: newFakeHosts()}
}

func lockHome(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home, filepath.Join(home, ".agents-manager-codex-install.lock")
}

func runLockedInstallCtx(ctx context.Context, r *Real, inner string) (string, *InstallError) {
	out, err := r.localSh(ctx, ports.HostFence{}, LockedScript(CodexInstallLock, inner), 60*time.Second)
	if err != nil {
		return "", classifyInstallError(err.Error())
	}
	return out, nil
}

func runLockedInstall(t *testing.T, r *Real, inner string) (string, *InstallError) {
	t.Helper()
	return runLockedInstallCtx(context.Background(), r, inner)
}

func boundedHold(release string) string {
	return fmt.Sprintf("i=0; while [ ! -e '%s' ] && [ $i -lt 1200 ]; do sleep 0.05; i=$((i+1)); done", release)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func lockExists(lock string) bool {
	_, err := os.Lstat(lock)
	return err == nil
}

func writeShim(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestTheHostLockExcludesASecondInstallerAndReclaimsAStaleLock(t *testing.T) {
	home, lock := lockHome(t)
	release := filepath.Join(home, "release-installer")
	marker := filepath.Join(home, "second-ran")
	var mu sync.Mutex
	var outerPID int
	r := lockRunner(func(pid int) { mu.Lock(); outerPID = pid; mu.Unlock() })
	holder := make(chan *InstallError, 1)
	holderDone := make(chan struct{})
	go func() {
		_, ie := runLockedInstallCtx(context.Background(), r, boundedHold(release))
		holder <- ie
		close(holderDone)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0o600)
		select {
		case <-holderDone:
		case <-time.After(20 * time.Second):
			mu.Lock()
			pid := outerPID
			mu.Unlock()
			if pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	eventually(t, "the first installer to take the lock", func() bool { return lockExists(lock) })

	busy, err := r.InstallerBusy(context.Background(), "local", "codex", ports.HostFence{})
	if err != nil || !busy {
		t.Fatalf("while the lock is held the probe must say busy: busy=%v err=%v", busy, err)
	}
	_, ie := runLockedInstall(t, r, "touch '"+marker+"'")
	if ie == nil || !ie.Locked || !strings.Contains(ie.Message, LockedMark) || !strings.Contains(ie.Message, "exit status: 75") {
		t.Fatalf("a second installer must be refused as locked: %+v", ie)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the second installer's body ran while the lock was held")
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case first := <-holder:
		if first != nil {
			t.Fatalf("the first installer must finish cleanly: %+v", first)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the first installer did not finish")
	}
	if lockExists(lock) {
		t.Fatal("the lock must be released after the installer finishes")
	}
	if busy, err := r.InstallerBusy(context.Background(), "local", "codex", ports.HostFence{}); err != nil || busy {
		t.Fatalf("a released lock must probe as free: busy=%v err=%v", busy, err)
	}

	if err := os.Symlink("99999999:deadnonce", lock); err != nil {
		t.Fatal(err)
	}
	if _, ie := runLockedInstall(t, r, "touch '"+marker+"'"); ie != nil {
		t.Fatalf("a stale lock must be reclaimed: %+v", ie)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the reclaiming installer's body must run")
	}
	if lockExists(lock) {
		t.Fatal("the reclaiming installer must release the lock afterwards")
	}

	_, ie = runLockedInstall(t, r, "echo boom >&2; exit 6")
	if ie == nil || ie.Locked || !strings.Contains(ie.Message, "boom") || !strings.Contains(ie.Message, "exit status: 6") {
		t.Fatalf("a failing installer must report its output and not look locked: %+v", ie)
	}
	if lockExists(lock) {
		t.Fatal("a failing installer must release the lock too")
	}
}

func TestConcurrentReclaimersOfAStaleLockNeverRunTwoInstallers(t *testing.T) {
	home, lock := lockHome(t)
	ran := filepath.Join(home, "ran.log")
	release := filepath.Join(home, "release-installer")
	if err := os.Symlink("99999999:deadnonce", lock); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	r := lockRunner(nil)
	const n = 8
	results := make(chan *InstallError, n)
	for range n {
		go func() {
			_, ie := runLockedInstall(t, r, "echo ran >> '"+ran+"'; "+boundedHold(release))
			results <- ie
		}()
	}
	locked := 0
	for locked < n-1 {
		select {
		case ie := <-results:
			if ie == nil || !ie.Locked {
				t.Fatalf("while one installer holds the lock every other must be locked, got %+v", ie)
			}
			locked++
		case <-time.After(20 * time.Second):
			t.Fatalf("only %d of %d competitors reported", locked, n-1)
		}
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case ie := <-results:
		if ie != nil {
			t.Fatalf("the one installer that got the lock must finish cleanly: %+v", ie)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the winning installer did not finish")
	}
	body, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(body), "ran\n"); got != 1 {
		t.Fatalf("installer bodies run = %d, want exactly 1", got)
	}
}

func TestAnUnreadableLockTargetNeverLooksFreeNorGetsReleased(t *testing.T) {
	home, lock := lockHome(t)
	marker := filepath.Join(home, "ran")
	if err := os.WriteFile(lock, []byte("not a symlink"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := lockRunner(nil)
	_, ie := runLockedInstall(t, r, "touch '"+marker+"'")
	if ie == nil || !ie.Locked || !strings.Contains(ie.Message, "owner probe unavailable") {
		t.Fatalf("an unreadable lock must be refused as an unknown owner: %+v", ie)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the body ran past an unreadable lock")
	}
	if b, err := os.ReadFile(lock); err != nil || string(b) != "not a symlink" {
		t.Fatalf("the unreadable lock must be neither released nor replaced: %q %v", b, err)
	}
	busy, err := r.InstallerBusy(context.Background(), "local", "codex", ports.HostFence{})
	if err == nil || busy {
		t.Fatalf("an unreadable lock must not probe as free: busy=%v err=%v", busy, err)
	}
}

func TestAnUnreadableOrUnrecognizedProcessListNeverReleasesALiveLock(t *testing.T) {
	realPS, err := exec.LookPath("ps")
	if err != nil {
		t.Skip("no ps on this host")
	}
	cases := map[string]string{
		"unreadable":   "exit 1",
		"unrecognized": "echo 'garbage line with extra fields'",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			home, lock := lockHome(t)
			marker := filepath.Join(home, "ran")
			const nonce = "live-nonce"
			owner := exec.Command("/bin/sh", "-c", "sleep 60; true", "AM_CODEX_INSTALL_OWNER="+nonce)
			owner.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := owner.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = owner.Process.Kill()
				_ = owner.Wait()
			})
			if err := os.Symlink(fmt.Sprintf("%d:%s", owner.Process.Pid, nonce), lock); err != nil {
				t.Fatal(err)
			}
			shim := t.TempDir()
			writeShim(t, shim, "ps", fmt.Sprintf(`case "$*" in *-A*) %s ;; *) exec %q "$@" ;; esac`, body, realPS))
			t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))

			r := lockRunner(nil)
			_, ie := runLockedInstall(t, r, "touch '"+marker+"'")
			if ie == nil || !ie.Locked || !strings.Contains(ie.Message, "owner probe unavailable") {
				t.Fatalf("an unreadable process list must refuse as an unknown owner: %+v", ie)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the body ran past a live lock")
			}
			if target, err := os.Readlink(lock); err != nil || target != fmt.Sprintf("%d:%s", owner.Process.Pid, nonce) {
				t.Fatalf("the live lock must not be released: %q %v", target, err)
			}
			if _, err := r.InstallerBusy(context.Background(), "local", "codex", ports.HostFence{}); err == nil {
				t.Fatal("an unknown owner must not probe as free")
			}
		})
	}
}

func survivesOuterDeath(t *testing.T, dropControl func(cancel context.CancelFunc, pid int)) {
	home, lock := lockHome(t)
	release := filepath.Join(home, "release-installer")
	marker := filepath.Join(home, "second-ran")
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var outerPID int
	r := lockRunner(func(pid int) { mu.Lock(); outerPID = pid; mu.Unlock() })
	first := make(chan *InstallError, 1)
	go func() {
		_, ie := runLockedInstallCtx(ctx, r, boundedHold(release))
		first <- ie
	}()
	t.Cleanup(func() {
		cancel()
		_ = os.WriteFile(release, nil, 0o600)
	})
	eventually(t, "the installer to take the lock", func() bool { return lockExists(lock) })

	mu.Lock()
	pid := outerPID
	mu.Unlock()
	dropControl(cancel, pid)
	select {
	case ie := <-first:
		if ie == nil || ie.Locked {
			t.Fatalf("the dropped control must surface as a failed call, not success or lock: %+v", ie)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the dropped control call did not return")
	}
	if !lockExists(lock) {
		t.Fatal("the lock must survive the dropped control while the installer still runs")
	}
	if _, ie := runLockedInstall(t, r, "touch '"+marker+"'"); ie == nil || !ie.Locked {
		t.Fatalf("a second installer must still be refused while the first runs: %+v", ie)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the second installer's body ran while the first was still running")
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the installer to exit and release the lock", func() bool { return !lockExists(lock) })
}

func TestARemoteInstallLockSurvivesAControlDisconnectUntilTheInstallerExits(t *testing.T) {
	survivesOuterDeath(t, func(cancel context.CancelFunc, _ int) { cancel() })
}

func TestARemoteInstallLockSurvivesAHelperSigkillUntilTheInstallerExits(t *testing.T) {
	survivesOuterDeath(t, func(_ context.CancelFunc, pid int) {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}
