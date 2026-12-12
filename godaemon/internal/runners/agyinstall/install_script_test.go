package agyinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const scriptTestURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.3.0-6233328509124608/darwin-arm/cli_mac_arm64.tar.gz"

type agyTarball struct {
	path string
	sha  string
}

func writeAgyTarball(t *testing.T, dir, member, binVersion string) agyTarball {
	t.Helper()
	body := fmt.Sprintf("#!/bin/sh\necho \"$AGY_CLI_DISABLE_AUTO_UPDATE\" >> %q\necho %s\n", filepath.Join(dir, "seen"), binVersion)
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: member, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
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
	return agyTarball{path: path, sha: hex.EncodeToString(sum[:])}
}

func scriptManifest(tb agyTarball, version string) Manifest {
	return Manifest{Version: version, URL: "file://" + tb.path, SHA512: tb.sha}
}

func runInstallScript(t *testing.T, home string, m Manifest) (int, string) {
	t.Helper()
	tmp := filepath.Join(home, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", InstallBody(m))
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + tmp, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exitErr):
		return exitErr.ExitCode(), string(out)
	default:
		t.Fatalf("sh 跑不起來：%v", err)
		return -1, ""
	}
}

func agyBinPath(home string) string {
	return filepath.Join(home, ".local", "bin", "agy")
}

func seedOldAgy(t *testing.T, home string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(agyBinPath(home)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyBinPath(home), []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func installLeftovers(t *testing.T, home string) []string {
	t.Helper()
	var left []string
	tmpEntries, err := os.ReadDir(filepath.Join(home, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tmpEntries {
		left = append(left, "tmp/"+e.Name())
	}
	binEntries, err := os.ReadDir(filepath.Join(home, ".local", "bin"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range binEntries {
		if strings.HasPrefix(e.Name(), ".agy.new") {
			left = append(left, "bin/"+e.Name())
		}
	}
	return left
}

func requireOldAgyKept(t *testing.T, home string) {
	t.Helper()
	got, err := os.ReadFile(agyBinPath(home))
	if err != nil {
		t.Fatalf("既有的 agy 不見了：%v", err)
	}
	if string(got) != "OLD" {
		t.Fatalf("既有的 agy 被換掉了：%q", got)
	}
}

func TestAGoodTarballReplacesTheInstalledAgyWithAutoUpdateOffAndLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tb := writeAgyTarball(t, dir, "antigravity", "1.3.0")
	seedOldAgy(t, home)
	code, out := runInstallScript(t, home, scriptManifest(tb, "1.3.0"))
	if code != 0 {
		t.Fatalf("exit %d：%s", code, out)
	}
	if want := "AM_AGY_INSTALLED " + agyBinPath(home) + " 1.3.0"; !strings.Contains(out, want) {
		t.Fatalf("缺成功標記 %q：%s", want, out)
	}
	if got, _ := os.ReadFile(agyBinPath(home)); string(got) == "OLD" {
		t.Fatal("好的安裝包沒有取代舊的 agy")
	}
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(string(seen), "\n"); first != "true" {
		t.Fatalf("驗版本時沒帶 AGY_CLI_DISABLE_AUTO_UPDATE=true：%q", seen)
	}
	if left := installLeftovers(t, home); len(left) != 0 {
		t.Fatalf("安裝後留下暫存：%v", left)
	}
}

func TestAWrongHashStopsBeforeAnythingIsUnpackedAndKeepsTheOldAgy(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tb := writeAgyTarball(t, dir, "antigravity", "1.3.0")
	seedOldAgy(t, home)
	m := scriptManifest(tb, "1.3.0")
	m.SHA512 = strings.Repeat("0", 128)
	code, out := runInstallScript(t, home, m)
	if code != 73 || !strings.Contains(out, "AM_AGY_SHA512_MISMATCH") {
		t.Fatalf("want exit 73 with AM_AGY_SHA512_MISMATCH, got %d：%s", code, out)
	}
	requireOldAgyKept(t, home)
	if _, err := os.Stat(filepath.Join(dir, "seen")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hash 沒過的安裝包不能被執行：%v", err)
	}
	if left := installLeftovers(t, home); len(left) != 0 {
		t.Fatalf("失敗後留下暫存：%v", left)
	}
}

func TestABinaryThatReportsAnotherVersionNeverReplacesTheInstalledAgy(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tb := writeAgyTarball(t, dir, "antigravity", "1.2.9")
	seedOldAgy(t, home)
	code, out := runInstallScript(t, home, scriptManifest(tb, "1.3.0"))
	if code != 75 || !strings.Contains(out, "AM_AGY_VERSION_MISMATCH want=1.3.0 got=1.2.9") {
		t.Fatalf("want exit 75 with AM_AGY_VERSION_MISMATCH want=1.3.0 got=1.2.9, got %d：%s", code, out)
	}
	requireOldAgyKept(t, home)
	if left := installLeftovers(t, home); len(left) != 0 {
		t.Fatalf("失敗後留下暫存：%v", left)
	}
}

func TestATarballWithoutTheBinaryFailsCleanlyAndKeepsTheOldAgy(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tb := writeAgyTarball(t, dir, "something-else", "1.3.0")
	seedOldAgy(t, home)
	code, out := runInstallScript(t, home, scriptManifest(tb, "1.3.0"))
	if code != 74 || !strings.Contains(out, "AM_AGY_EXTRACT_FAILED") {
		t.Fatalf("want exit 74 with AM_AGY_EXTRACT_FAILED, got %d：%s", code, out)
	}
	requireOldAgyKept(t, home)
	if left := installLeftovers(t, home); len(left) != 0 {
		t.Fatalf("失敗後留下暫存：%v", left)
	}
}

func TestAnUnreachableDownloadFailsCleanlyAndKeepsTheOldAgy(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	seedOldAgy(t, home)
	m := Manifest{Version: "1.3.0", URL: "file://" + filepath.Join(dir, "missing", "agy.tgz"), SHA512: strings.Repeat("0", 128)}
	code, out := runInstallScript(t, home, m)
	if code != 71 || !strings.Contains(out, "AM_AGY_DOWNLOAD_FAILED") {
		t.Fatalf("want exit 71 with AM_AGY_DOWNLOAD_FAILED, got %d：%s", code, out)
	}
	requireOldAgyKept(t, home)
	if left := installLeftovers(t, home); len(left) != 0 {
		t.Fatalf("失敗後留下暫存：%v", left)
	}
}
