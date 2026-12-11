package supapi

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func rustRepoRoot(t *testing.T) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
}

func readRustFile(t *testing.T, rel string) string {
	raw, err := os.ReadFile(filepath.Join(rustRepoRoot(t), rel))
	if err != nil {
		t.Skipf("rust source unavailable: %v", err)
	}
	return string(raw)
}

func rustDurations(t *testing.T, src, decl string) []time.Duration {
	i := strings.Index(src, decl)
	if i < 0 {
		t.Fatalf("missing %s", decl)
	}
	eq := i + strings.Index(src[i:], "=")
	end := strings.Index(src[eq:], ";")
	body := src[eq : eq+end]
	re := regexp.MustCompile(`from_(secs|millis)\((\d+)\)`)
	var out []time.Duration
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		n, _ := strconv.Atoi(m[2])
		if m[1] == "secs" {
			out = append(out, time.Duration(n)*time.Second)
		} else {
			out = append(out, time.Duration(n)*time.Millisecond)
		}
	}
	return out
}

func eqDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRuntimeConstantsMatchRust(t *testing.T) {
	src := readRustFile(t, "daemon/src/runners/supervisor/runtime.rs")
	if got := rustDurations(t, src, "const TICK: Duration"); !eqDurations(got, []time.Duration{controllerTick}) {
		t.Fatalf("tick %v vs go %v", got, controllerTick)
	}
	if got := rustDurations(t, src, "const CURRENT_READ_RETRY: Duration"); !eqDurations(got, []time.Duration{currentReadRetry}) {
		t.Fatalf("read retry %v vs go %v", got, currentReadRetry)
	}
	if got := rustDurations(t, src, "const RESPAWN_RETRY:"); !eqDurations(got, RespawnRetry) {
		t.Fatalf("respawn retry %v vs go %v", got, RespawnRetry)
	}
}

func TestPanicRetryMatchesRust(t *testing.T) {
	src := readRustFile(t, "crates/am-base/src/background_loop.rs")
	if got := rustDurations(t, src, "const PANIC_RETRY: [Duration; 5] = [\n"); !eqDurations(got, panicRetry) {
		t.Fatalf("panic retry %v vs go %v", got, panicRetry)
	}
}
