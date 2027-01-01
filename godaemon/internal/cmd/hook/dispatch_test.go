package hook

import (
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
)

func dispatch(t *testing.T, args []string, stdin io.Reader) string {
	t.Helper()
	var out, errs bytes.Buffer
	if code := Run(append([]string{"agy-dispatch"}, args...), stdin, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	return strings.TrimSpace(out.String())
}

func TestAgyDispatchAnswersLikeTheShellDispatcher(t *testing.T) {
	dir := t.TempDir()
	data := base64.RawURLEncoding.EncodeToString([]byte(dir))
	other := base64.RawURLEncoding.EncodeToString([]byte("other"))
	call := func(line string) io.Reader {
		return strings.NewReader(`{"toolCall":{"name":"run_command","args":{"CommandLine":"` + line + `"}}}`)
	}
	t.Setenv("AM_BOT_ID", agy.ProbeBot)
	t.Setenv("AM_HOOK_TOKEN", "t")
	t.Setenv("AM_INSTANCE", "")
	t.Setenv("AM_PORT", "1")
	if got := dispatch(t, []string{"PreToolUse", data}, call("echo ready")); got != "" {
		t.Errorf("harmless = %q", got)
	}
	if got := dispatch(t, []string{"PreToolUse", data}, call("kill -9 -1")); !strings.Contains(got, `"deny"`) {
		t.Errorf("broad kill = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "bots")); !os.IsNotExist(err) {
		t.Errorf("the readiness bot left files behind: %v", err)
	}
	if got := dispatch(t, []string{"PreToolUse", data, other}, call("kill -9 -1")); got != "" {
		t.Errorf("another instance = %q", got)
	}
	if got := dispatch(t, []string{"Stop", data, other}, strings.NewReader("{}")); got != "{}" {
		t.Errorf("another instance Stop = %q", got)
	}
	if got := dispatch(t, []string{"state", data}, strings.NewReader("{}")); got != "" {
		t.Errorf("state = %q", got)
	}
	if got := dispatch(t, []string{"PreToolUse", "!!"}, call("echo ready")); !strings.Contains(got, `"deny"`) {
		t.Errorf("bad argument = %q", got)
	}
	t.Setenv("AM_HOOK_TOKEN", "")
	if got := dispatch(t, []string{"PreToolUse", data}, call("kill -9 -1")); got != "" {
		t.Errorf("outside a pane = %q", got)
	}
}

func TestAgyDispatchDeniesWhenTheGuardTakesTooLong(t *testing.T) {
	old := dispatchGuardLimit
	dispatchGuardLimit = 20 * time.Millisecond
	t.Cleanup(func() { dispatchGuardLimit = old })
	t.Setenv("AM_BOT_ID", "b")
	t.Setenv("AM_HOOK_TOKEN", "t")
	t.Setenv("AM_INSTANCE", "")
	r, w := io.Pipe()
	defer func() {
		_ = w.Close()
		time.Sleep(100 * time.Millisecond)
	}()
	data := base64.RawURLEncoding.EncodeToString([]byte(t.TempDir()))
	if got := dispatch(t, []string{"PreToolUse", data}, r); !strings.Contains(got, `"deny"`) {
		t.Errorf("slow guard = %q", got)
	}
}
