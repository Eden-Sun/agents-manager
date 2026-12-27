//go:build unix

package agyinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
)

func runInstallScriptWithPath(t *testing.T, home, path string, m Manifest) (int, string) {
	t.Helper()
	tmp := filepath.Join(home, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", InstallBody(m))
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + tmp, "PATH=" + path}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	t.Fatalf("sh 跑不起來：%v", err)
	return -1, ""
}

func inodeOf(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

func TestAFailedCopyLeavesNoPartialBinaryAndKeepsTheOldAgyWithItsMode(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tb := writeAgyTarball(t, dir, "antigravity", "1.3.0")
	seedOldAgy(t, home)
	if err := os.Chmod(agyBinPath(home), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "shim")
	if err := os.Mkdir(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	cp := "#!/bin/sh\nprintf partial > \"$2\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(shim, "cp"), []byte(cp), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out := runInstallScriptWithPath(t, home, shim+":"+os.Getenv("PATH"), scriptManifest(tb, "1.3.0"))
	if code == 0 {
		t.Fatalf("a failed copy must fail the install：%s", out)
	}
	requireOldAgyKept(t, home)
	if fi, err := os.Stat(agyBinPath(home)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the old agy's mode changed: %v %v", fi, err)
	}
	if left := installLeftovers(t, home); len(left) != 0 {
		t.Fatalf("leftovers after a failed copy: %v", left)
	}
}

func TestTheNewAgyArrivesByRenameNotByWritingOverTheOld(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tb := writeAgyTarball(t, dir, "antigravity", "1.3.0")
	seedOldAgy(t, home)
	before := inodeOf(t, agyBinPath(home))
	code, out := runInstallScript(t, home, scriptManifest(tb, "1.3.0"))
	if code != 0 {
		t.Fatalf("exit %d：%s", code, out)
	}
	if after := inodeOf(t, agyBinPath(home)); after == before {
		t.Fatal("the installed agy reused the old file's inode: it was written over, not swapped in by rename")
	}
}

func TestTheInstallRunsUnderTheHostLock(t *testing.T) {
	svc, env, _, _ := newInstallFixture(t, 100)
	svc.d.Detector = publishingDetector{cache: svc.d.Tools, version: "1.3.0"}
	if _, err := svc.Install(context.Background(), installTestHost+"-lock"); err != nil {
		t.Fatal(err)
	}
	last := env.scripts[len(env.scripts)-1]
	if !strings.Contains(last, cliupdate.LockedMark) || !strings.Contains(last, InstallLock) {
		t.Fatal("the install body must run inside the host install lock")
	}
}

func lockedRun(t *testing.T, home, body string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", cliupdate.LockedScript(InstallLock, body))
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	return cmd
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lockPresent(home string) bool {
	_, err := os.Lstat(filepath.Join(home, ".agents-manager-agy-install.lock"))
	return err == nil
}

func TestAnAgyInstallLockHeldByAnotherRunIsNotEnteredAndIsReleasedAfterSuccessOrFailure(t *testing.T) {
	home := t.TempDir()
	holderBody := `i=0; while [ ! -f "$HOME/release" ] && [ $i -lt 400 ]; do sleep 0.05; i=$((i+1)); done; touch "$HOME/holder-ran"`
	holder := lockedRun(t, home, holderBody)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the holder to take the lock", func() bool { return lockPresent(home) })

	out, err := lockedRun(t, home, `touch "$HOME/second-ran"`).CombinedOutput()
	var ee *exec.ExitError
	if err == nil || !asExit(err, &ee) || ee.ExitCode() != cliupdate.LockedExit || !strings.Contains(string(out), cliupdate.LockedMark) {
		t.Fatalf("a second run must be refused while the lock is held: err=%v out=%s", err, out)
	}
	if _, statErr := os.Stat(filepath.Join(home, "second-ran")); statErr == nil {
		t.Fatal("the body ran while another install held the lock")
	}

	if err := os.WriteFile(filepath.Join(home, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- holder.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the holder did not finish")
	}
	if lockPresent(home) {
		t.Fatal("the lock was not released after a successful body")
	}

	if err := lockedRun(t, home, `exit 3`).Run(); err == nil {
		t.Fatal("a failing body must fail the wrapper")
	}
	if lockPresent(home) {
		t.Fatal("the lock was not released after a failing body")
	}
	if err := lockedRun(t, home, `touch "$HOME/after"`).Run(); err != nil {
		t.Fatalf("the lock must be reusable after release: %v", err)
	}
}

func asExit(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

func TestAnArchiveWhoseAgyIsASymlinkIsRefusedAndKeepsTheOldAgy(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	decoy := filepath.Join(dir, "decoy")
	if err := os.WriteFile(decoy, []byte("#!/bin/sh\necho 1.3.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "antigravity", Typeflag: tar.TypeSymlink, Linkname: decoy, Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agy.tgz")
	if err := os.WriteFile(path, raw.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(raw.Bytes())
	seedOldAgy(t, home)
	code, out := runInstallScript(t, home, Manifest{Version: "1.3.0", URL: "file://" + path, SHA512: hex.EncodeToString(sum[:])})
	if code != 74 || !strings.Contains(out, "not a regular file") {
		t.Fatalf("exit %d, want 74 with a not-a-regular-file reason：%s", code, out)
	}
	requireOldAgyKept(t, home)
}

func TestACurlZeroExitWithoutAValidDownloadStillFailsAndKeepsTheOldAgy(t *testing.T) {
	cases := []struct {
		name   string
		url    string
		script string
	}{
		{
			name:   "missing file with zero exit",
			url:    "file:///nonexistent/agy.tgz",
			script: "#!/bin/sh\nprintf '000'\nexit 0\n",
		},
		{
			name:   "empty file with zero exit",
			url:    "https://example.invalid/agy.tgz",
			script: "#!/bin/sh\nout=''\nwhile [ $# -gt 0 ]; do if [ \"$1\" = -o ]; then out=$2; shift; fi; shift; done\n: > \"$out\"\nprintf '200'\nexit 0\n",
		},
		{
			name:   "http 503 with zero exit",
			url:    "https://example.invalid/agy.tgz",
			script: "#!/bin/sh\nout=''\nwhile [ $# -gt 0 ]; do if [ \"$1\" = -o ]; then out=$2; shift; fi; shift; done\nprintf 'error' > \"$out\"\nprintf '503'\nexit 0\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			home := filepath.Join(dir, "home")
			seedOldAgy(t, home)
			shim := filepath.Join(dir, "shim")
			if err := os.Mkdir(shim, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(shim, "curl"), []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			m := Manifest{Version: "1.3.0", URL: tc.url, SHA512: strings.Repeat("0", 128)}
			code, out := runInstallScriptWithPath(t, home, shim+":"+os.Getenv("PATH"), m)
			if code != 71 || !strings.Contains(out, "AM_AGY_DOWNLOAD_FAILED") {
				t.Fatalf("want exit 71 with AM_AGY_DOWNLOAD_FAILED, got %d：%s", code, out)
			}
			requireOldAgyKept(t, home)
			if left := installLeftovers(t, home); len(left) != 0 {
				t.Fatalf("leftovers: %v", left)
			}
		})
	}
}
