package muse

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeExec struct {
	script string
	stdin  []byte
	exit   int
}

func (f *fakeExec) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakeExec) Exec(_ context.Context, _ ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	f.script = cmd
	f.stdin = append([]byte(nil), stdin...)
	return ports.ExecResult{ExitCode: f.exit}, nil
}

func (f *fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return nil
}

func (f *fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, fs.ErrNotExist
}

func TestResolveModelMapsOnlyTheAlias(t *testing.T) {
	if real, api := ResolveModel(APIModelID); real != APIModelRealID || !api {
		t.Fatalf("alias resolved to %q api=%v", real, api)
	}
	for _, id := range []string{"muse-ember-1.1", "muse-other-2", ""} {
		if real, api := ResolveModel(id); api || real != id {
			t.Fatalf("%q resolved to %q api=%v", id, real, api)
		}
	}
	if !IsAPIModel(" " + APIModelID + " ") {
		t.Fatal("trimmed alias must be api mode")
	}
	if got := APIConfigHome("/home/u/"); got != "/home/u/.muse-api" {
		t.Fatalf("api config home = %q", got)
	}
}

func TestPrepareAPIKeyKeepsKeyOutOfTheScript(t *testing.T) {
	key := []byte("test-key-value-that-must-not-leak")
	fake := &fakeExec{}
	fence := ports.HostFence{HostID: "local"}
	if err := PrepareAPIKey(context.Background(), fake, fence, "/home/u", key); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fake.script, string(key)) {
		t.Fatal("key leaked into the script")
	}
	if string(fake.stdin) != string(key) {
		t.Fatal("key must travel on stdin only")
	}
	if !strings.Contains(fake.script, "muse auth set --api-key-stdin") || !strings.Contains(fake.script, "/home/u/.muse-api") {
		t.Fatalf("script does not prepare the api config home: %q", fake.script)
	}
	failing := &fakeExec{exit: 3}
	err := PrepareAPIKey(context.Background(), failing, fence, "/home/u", key)
	if err == nil || strings.Contains(err.Error(), string(key)) {
		t.Fatalf("failure must be generic, got %v", err)
	}
}

func TestReadLoginAnswerTreatsAPIKeyAsConfigured(t *testing.T) {
	loggedIn, known := ReadLoginAnswer(`{"allowance":null,"reason":"api_key"}`)
	if !loggedIn || !known {
		t.Fatalf("api_key answer = %v known=%v", loggedIn, known)
	}
	if loggedIn, known := ReadLoginAnswer(`{"allowance":null,"reason":"server_sent_no_usage"}`); loggedIn || known {
		t.Fatalf("no-usage answer = %v known=%v", loggedIn, known)
	}
}

func TestIsAPIBillingFailureLine(t *testing.T) {
	for _, line := range []string{
		"error: API returned 402 Payment Required",
		"muse exec: invalid api key",
		"Error: your API key was rejected",
	} {
		if !IsAPIBillingFailureLine(line) {
			t.Fatalf("billing failure not recognized: %q", line)
		}
	}
	for _, line := range []string{
		"",
		"not logged in; run muse login",
		"◆ Thinking (5s · esc to interrupt)",
		"worked for 402 seconds",
	} {
		if IsAPIBillingFailureLine(line) {
			t.Fatalf("not a billing failure: %q", line)
		}
	}
}
