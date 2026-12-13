package quota

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func runBatchScript(t *testing.T, script string) (string, string, error) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatalf("python3 is required to run the batch script: %v", err)
	}
	cmd := exec.Command("sh", "-c", script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func TestBatchFixturePythonFailsWithAnIndentationError(t *testing.T) {
	t.Parallel()
	stdout, stderr, err := runBatchScript(t, batchFixture(t))
	if err != nil {
		t.Fatalf("fixture body: %v (the trailing exit 0 should keep it successful)", err)
	}
	if stdout != "" || !bytes.Contains([]byte(stderr), []byte("IndentationError")) {
		t.Fatalf("fixture body stdout=%q stderr=%q; want an empty stdout and an IndentationError (issue #2477)", stdout, stderr)
	}
}

func TestBatchScriptRunsUnderPython3AndYieldsSetNoneAndKeep(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	setDir := filepath.Join(root, "set")
	noneDir := filepath.Join(root, "none")
	noValDir := filepath.Join(root, "noval")
	keepDir := filepath.Join(root, "keep")
	for _, d := range []string{setDir, noValDir, keepDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile := func(path, body string, mt time.Time) int64 {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return st.ModTime().UnixNano()
	}
	const setExpiry = int64(1795363200000)
	setMt := writeFile(filepath.Join(setDir, ".credentials.json"),
		fmt.Sprintf(`{"claudeAiOauth":{"refreshTokenExpiresAt":%d}}`, setExpiry), time.Unix(1_700_000_123, 456_789_012))
	noValMt := writeFile(filepath.Join(noValDir, ".credentials.json"),
		`{"claudeAiOauth":{"expiresAt":123}}`, time.Unix(1_700_000_200, 0))
	keepMt := writeFile(filepath.Join(keepDir, ".credentials.json"),
		`{"claudeAiOauth":{"refreshTokenExpiresAt":999}}`, time.Unix(1_700_000_300, 0))

	dirs := map[string]string{
		"ccset":   setDir,
		"ccnone":  noneDir,
		"ccnoval": noValDir,
		"cckeep":  keepDir,
	}
	keepPrev := int64(42)
	prev := map[string]AccountCredCache{
		"cckeep": {Mtime: ptrStr(fmt.Sprint(keepMt)), ExpiresAt: &keepPrev},
	}
	script := BuildRemoteBatchScript(dirs, prev, false)
	stdout, stderr, err := runBatchScript(t, script)
	if err != nil {
		t.Fatalf("batch script: %v\nstderr: %s", err, stderr)
	}
	if stderr != "" {
		t.Fatalf("batch script wrote to stderr: %s", stderr)
	}

	got, ok := ParseRemoteBatchOutput(stdout, dirs, prev)
	if !ok {
		t.Fatalf("output not parsed: %q", stdout)
	}
	want := map[string]AccountCredCache{
		"ccset":   {Mtime: ptrStr(fmt.Sprint(setMt)), ExpiresAt: ptrInt(setExpiry)},
		"ccnone":  {},
		"ccnoval": {Mtime: ptrStr(fmt.Sprint(noValMt))},
		"cckeep":  {Mtime: ptrStr(fmt.Sprint(keepMt)), ExpiresAt: ptrInt(42)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed = %+v\nwant   = %+v\nraw output:\n%s", got, want, stdout)
	}
}

func ptrStr(s string) *string { return &s }

func ptrInt(n int64) *int64 { return &n }
