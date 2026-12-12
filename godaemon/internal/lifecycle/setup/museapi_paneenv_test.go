package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const museAPITestKey = "test-key-value-that-must-not-leak"

func museAPIHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, "")
	keyPath := filepath.Join(h.dir, "muse-api-key")
	write(t, keyPath, museAPITestKey+"\n", 0o600)
	h.cfg.SetSnapshot(ports.ConfigSnapshot{MuseAPI: ports.MuseAPIConfig{Enabled: true, KeyFile: keyPath}})
	h.exec.handler = shellRun()
	return h, keyPath
}

func TestMuseAPIBotPaneEnvUsesDaemonAPIConfigHome(t *testing.T) {
	h, _ := museAPIHarness(t)
	write(t, filepath.Join(h.home, ".muse-api", "muse", "auth.json"), "{}", 0o600)
	env := paneEnv(t, h, "muse", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	equal(t, env["XDG_CONFIG_HOME"], filepath.Join(h.home, ".muse-api"))
	if _, ok := env["XDG_DATA_HOME"]; ok {
		t.Fatal("XDG_DATA_HOME must stay unset so sessions stay in the default data home")
	}
	for k, v := range env {
		if strings.Contains(v, museAPITestKey) {
			t.Fatalf("key leaked into pane env %s", k)
		}
	}
	for _, call := range h.exec.calls {
		if strings.Contains(call, museAPITestKey) {
			t.Fatal("key leaked into an exec script")
		}
	}
	sub := paneEnv(t, h, "muse", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelRealID) })
	if _, ok := sub["XDG_CONFIG_HOME"]; ok {
		t.Fatal("subscription muse bot must not get the API config home")
	}
}

func authSetCalls(h *harness) int {
	n := 0
	for _, call := range h.exec.calls {
		if strings.Contains(call, "muse auth set --api-key-stdin") {
			n++
		}
	}
	return n
}

func TestMuseAPIBotPreparesKeyViaStdinOnce(t *testing.T) {
	h, keyPath := museAPIHarness(t)
	binDir := filepath.Join(h.dir, "fakebin")
	stdinFile := filepath.Join(h.dir, "fake-muse-stdin")
	write(t, filepath.Join(binDir, "muse"), "#!/bin/sh\ncat > \""+stdinFile+"\"\n", 0o755)
	h.exec.handler = shellRun("PATH=" + binDir + ":" + os.Getenv("PATH"))
	env := paneEnv(t, h, "muse", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	equal(t, env["XDG_CONFIG_HOME"], filepath.Join(h.home, ".muse-api"))
	got := strings.TrimSpace(read(t, stdinFile))
	if got != museAPITestKey {
		t.Fatal("fake muse must receive the key on stdin")
	}
	joined := strings.Join(h.exec.calls, "\n")
	if strings.Contains(joined, museAPITestKey) {
		t.Fatal("key leaked into an exec script")
	}
	if !strings.Contains(joined, "muse auth set --api-key-stdin") {
		t.Fatalf("prepare script missing:\n%s", joined)
	}
	authPath := filepath.Join(h.home, ".muse-api", "muse", "auth.json")
	write(t, authPath, "{}", 0o600)
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(authPath, past, past); err != nil {
		t.Fatal(err)
	}
	write(t, keyPath, "rotated-test-key-value\n", 0o600)
	paneEnv(t, h, "muse", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	if got := strings.TrimSpace(read(t, stdinFile)); got != "rotated-test-key-value" {
		t.Fatalf("rotated key must be re-set, stdin = %q", got)
	}
	if n := authSetCalls(h); n != 2 {
		t.Fatalf("auth set calls = %d, want 2 after rotation", n)
	}
	if err := os.Chtimes(authPath, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	paneEnv(t, h, "muse", localHost, func(hb *harnessBot) { hb.Model = ptr(muse.APIModelID) })
	if n := authSetCalls(h); n != 2 {
		t.Fatalf("auth set calls = %d, want still 2 when key is not newer", n)
	}
}

func TestMuseAPIBotRefusedRemotelyAndWhenDisabled(t *testing.T) {
	h, _ := museAPIHarness(t)
	h.exec.handler = shellRun()
	apiBot := testBot("muse")
	apiBot.Model = ptr(muse.APIModelID)
	if _, err := h.PaneEnv(t.Context(), apiBot, "box", "run", "n", nil); err == nil || !strings.Contains(err.Error(), "本機") {
		t.Fatalf("remote api bot must be refused with an explanation, got %v", err)
	}
	h.cfg.SetSnapshot(ports.ConfigSnapshot{})
	if _, err := h.PaneEnv(t.Context(), apiBot, localHost, "run", "n", nil); err == nil || !strings.Contains(err.Error(), "[muse_api]") {
		t.Fatalf("disabled api bot must be refused, got %v", err)
	}
}
