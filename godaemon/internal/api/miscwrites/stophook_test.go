package miscwrites

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fakeStopFiles struct {
	stopStatus  string
	stopErr     error
	guard       GuardState
	guardErr    error
	installErr  error
	calls       []string
	installs    int
	installVer  []string
	guardVer    []string
	recorded    []string
	statusCalls int
}

func (f *fakeStopFiles) StopStatus(context.Context, StopTarget) (string, error) {
	f.calls = append(f.calls, "status")
	f.statusCalls++
	return f.stopStatus, f.stopErr
}

func (f *fakeStopFiles) GuardStatus(_ context.Context, _ StopTarget, version string) (GuardState, error) {
	f.guardVer = append(f.guardVer, version)
	return f.guard, f.guardErr
}

func (f *fakeStopFiles) RecordGuard(host, codexHome, status string) {
	f.recorded = append(f.recorded, host+"|"+codexHome+"|"+status)
}

func (f *fakeStopFiles) InstallAndTrust(_ context.Context, _ StopTarget, version string) error {
	f.calls = append(f.calls, "install")
	f.installs++
	f.installVer = append(f.installVer, version)
	return f.installErr
}

func (f *fakeStopFiles) LockHome(context.Context, string, string) (func(), error) {
	f.calls = append(f.calls, "lock")
	return func() { f.calls = append(f.calls, "unlock") }, nil
}

type fakeStopHosts struct {
	enabled    bool
	names      []string
	identities []tools.Identity
	homeErr    map[string]error
	version    string
	versionErr error
}

func (h *fakeStopHosts) StopHookConfig() (bool, []string, error) {
	return h.enabled, h.names, nil
}

func (h *fakeStopHosts) CodexIdentities(context.Context, string) ([]tools.Identity, error) {
	return h.identities, nil
}

func (h *fakeStopHosts) HomeOf(_ context.Context, host string) (string, error) {
	if err := h.homeErr[host]; err != nil {
		return "", err
	}
	return "/home/codexuser", nil
}

func (h *fakeStopHosts) CodexVersion(context.Context, string) (string, error) {
	return h.version, h.versionErr
}

func stopRuntime(files *fakeStopFiles, hosts *fakeStopHosts) *Runtime {
	return &Runtime{StopHook: &StopHook{Files: files, Hosts: hosts, DataDir: "/data"}}
}

func trustRequest(t *testing.T, host string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{"host": host})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/codex/stop-hook/trust", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func lcOf(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want an *ports.LcError, got %T: %v", err, err)
	}
	return lc
}

func TestTrustLocksTheCodexHomeThenInstallsOnceAndRechecksBeforeUnlocking(t *testing.T) {
	files := &fakeStopFiles{stopStatus: "trusted", guard: GuardState{Status: "trusted"}}
	hosts := &fakeStopHosts{names: []string{"local"}, version: "0.173.0"}
	out, err := stopHookTrust(stopRuntime(files, hosts), trustRequest(t, "local"))
	if err != nil {
		t.Fatalf("trust: %v", err)
	}
	if want := []string{"lock", "install", "status", "unlock"}; !slices.Equal(files.calls, want) {
		t.Fatalf("calls = %q, want %q", files.calls, want)
	}
	if files.installs != 1 {
		t.Fatalf("install ran %d times, want exactly once", files.installs)
	}
	if !slices.Equal(files.installVer, []string{"0.173.0"}) || !slices.Equal(files.guardVer, []string{"0.173.0"}) {
		t.Fatalf("install version %q / guard version %q, want the detected 0.173.0 on both", files.installVer, files.guardVer)
	}
	entry, ok := out.body.(stopEntry)
	if !ok || entry.Status != "trusted" || entry.KillGuard != "trusted" || entry.CodexHome != "/home/codexuser/.codex" {
		t.Fatalf("response body = %+v, want the recheck after install", out.body)
	}
}

func TestAnUnreadableCodexVersionTrustsWithAnEmptyVersionSoNoFailurePolicyIsRequested(t *testing.T) {
	files := &fakeStopFiles{stopStatus: "trusted", guard: GuardState{Status: "trusted"}}
	hosts := &fakeStopHosts{names: []string{"local"}, versionErr: errors.New("codex --version timed out")}
	if _, err := stopHookTrust(stopRuntime(files, hosts), trustRequest(t, "local")); err != nil {
		t.Fatalf("trust with an unreadable version: %v", err)
	}
	if !slices.Equal(files.installVer, []string{""}) || !slices.Equal(files.guardVer, []string{""}) {
		t.Fatalf("install version %q / guard version %q, want an empty version on both", files.installVer, files.guardVer)
	}
	if codexhook.FailurePolicyFromVersion("") != codexhook.PolicyNone {
		t.Fatal("an empty version must map to no failure policy")
	}
}

func TestTrustRefusesAHostThatIsNotConfiguredBeforeTouchingAnyFile(t *testing.T) {
	files := &fakeStopFiles{}
	hosts := &fakeStopHosts{names: []string{"local"}, version: "0.173.0"}
	_, err := stopHookTrust(stopRuntime(files, hosts), trustRequest(t, "gpu"))
	if lc := lcOf(t, err); lc.Kind != ports.LcNotFound {
		t.Fatalf("kind = %v, want not found", lc.Kind)
	}
	if len(files.calls) != 0 {
		t.Fatalf("a refused host still touched the files: %q", files.calls)
	}
}

func TestAFailedInstallIsAConflictThatCarriesTheDetailAndStillReleasesTheHomeLock(t *testing.T) {
	files := &fakeStopFiles{installErr: errors.New("hooks.json 不是合法的 JSON")}
	hosts := &fakeStopHosts{names: []string{"local"}, version: "0.173.0"}
	_, err := stopHookTrust(stopRuntime(files, hosts), trustRequest(t, "local"))
	lc := lcOf(t, err)
	if lc.Kind != ports.LcConflict || lc.Body["error"] != "stop_hook_not_trustable" {
		t.Fatalf("error = %+v, want conflict stop_hook_not_trustable", lc)
	}
	if detail, _ := lc.Body["detail"].(string); !strings.Contains(detail, "hooks.json") {
		t.Fatalf("detail = %v, want the install error text", lc.Body["detail"])
	}
	if files.calls[len(files.calls)-1] != "unlock" {
		t.Fatalf("calls = %q, want the home lock released after the failure", files.calls)
	}
}

func TestAProbeThatFailsReportsEachEntryUnavailableWithoutInventingAStatus(t *testing.T) {
	files := &fakeStopFiles{stopErr: errors.New("permission denied"), guardErr: errors.New("permission denied")}
	hosts := &fakeStopHosts{enabled: true, names: []string{"local"}, version: "0.173.0"}
	out, err := stopHookReport(stopRuntime(files, hosts), httptest.NewRequest(http.MethodGet, "/api/codex/stop-hook", nil))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	report, ok := out.body.(stopReport)
	if !ok || len(report.Entries) != 1 {
		t.Fatalf("report = %+v, want one entry for the local default home", out.body)
	}
	e := report.Entries[0]
	if e.Status != hookUnavailable || e.KillGuard != hookUnavailable {
		t.Fatalf("entry = %+v, want unavailable for the stop hook and the kill guard", e)
	}
	if !slices.Equal(files.recorded, []string{"local|/home/codexuser/.codex|unavailable"}) {
		t.Fatalf("recorded guard = %q, want the unavailable label written for health", files.recorded)
	}
}

func TestAnUnresolvableHostIsListedUnavailableAndNeverProbed(t *testing.T) {
	files := &fakeStopFiles{stopStatus: "trusted"}
	hosts := &fakeStopHosts{
		enabled:    true,
		names:      []string{"gpu"},
		identities: []tools.Identity{{Name: "codex-a", Kind: "codex"}},
		homeErr:    map[string]error{"gpu": errors.New("host offline")},
		version:    "0.173.0",
	}
	out, err := stopHookReport(stopRuntime(files, hosts), httptest.NewRequest(http.MethodGet, "/api/codex/stop-hook", nil))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	report := out.body.(stopReport)
	if len(report.Entries) != 2 {
		t.Fatalf("entries = %d, want one per identity (default and codex-a)", len(report.Entries))
	}
	for _, e := range report.Entries {
		if e.Status != hookUnavailable || e.KillGuard != hookUnavailable {
			t.Fatalf("entry = %+v, want unavailable", e)
		}
	}
	if files.statusCalls != 0 {
		t.Fatalf("stop status was probed %d times for an unresolvable host", files.statusCalls)
	}
}
