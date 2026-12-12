//go:build unix

package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type assemblyHerdrCall struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func assemblyHerdrSocket(t *testing.T, session string) <-chan assemblyHerdrCall {
	t.Helper()
	socket := herdr.SessionSocket(os.Getenv("HOME"), session)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	calls := make(chan assemblyHerdrCall, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		var call assemblyHerdrCall
		if err := json.NewDecoder(conn).Decode(&call); err != nil {
			t.Errorf("decode herdr RPC: %v", err)
			return
		}
		calls <- call
		if err := json.NewEncoder(conn).Encode(map[string]any{"id": call.ID, "result": map[string]any{}}); err != nil {
			t.Errorf("reply to herdr RPC: %v", err)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return calls
}

func receivedAssemblyHerdrCall(t *testing.T, calls <-chan assemblyHerdrCall, method string) assemblyHerdrCall {
	t.Helper()
	select {
	case call := <-calls:
		if call.Method != method {
			t.Fatalf("herdr method = %q, want %q", call.Method, method)
		}
		return call
	case <-time.After(3 * time.Second):
		t.Fatalf("no %s RPC reached herdr", method)
		return assemblyHerdrCall{}
	}
}

func TestLiveAssemblySubscribesToHerdr(t *testing.T) {
	c := liveAssembly(t)
	session := c.hosts.sessions.LocalSession
	calls := assemblyHerdrSocket(t, session)
	client, ok := c.events.in.Sessions.Client(t.Context(), "local", session)
	if !ok {
		t.Fatal("live event subscriber has no herdr client")
	}
	stream, err := client.Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	call := receivedAssemblyHerdrCall(t, calls, "events.subscribe")
	var params struct {
		Subscriptions []struct{ Type string } `json:"subscriptions"`
	}
	if err := json.Unmarshal(call.Params, &params); err != nil ||
		len(params.Subscriptions) != 1 || params.Subscriptions[0].Type != "pane.exited" {
		t.Fatalf("unexpected subscription params: %s (%v)", call.Params, err)
	}
}

func TestShadowAssemblyMakesNoMainlineHerdrCalls(t *testing.T) {
	c := shadowCore(t, nil)
	assemblyHome(t)
	session := c.hosts.sessions.LocalSession
	calls := assemblyHerdrSocket(t, session)
	if _, ok := c.events.in.Sessions.Client(t.Context(), "local", session); ok {
		t.Error("shadow subscription obtained a live client")
	}
	fence, err := c.hosts.auth.Fence(t.Context(), "local")
	if err != nil || fence == nil {
		t.Fatalf("shadow local fence: %v (%v)", fence, err)
	}
	if prompter, ok := c.rt.HerdrPort.(sendwire.AgentPrompter); ok {
		_ = prompter.AgentPrompt(t.Context(), *fence, ports.SessionID(session), "fixture", "fixture text", time.Second)
	}
	file := filepath.Join(t.TempDir(), "readback")
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.rt.HostExec.ReadFile(t.Context(), *fence, file, 64); err == nil {
		t.Error("shadow read the local file")
	}
	select {
	case call := <-calls:
		t.Errorf("shadow sent %q to herdr", call.Method)
	default:
	}
}

func TestLiveAssemblySendsAgentPromptThroughHerdr(t *testing.T) {
	c := liveAssembly(t)
	ctx := t.Context()
	session := c.hosts.sessions.LocalSession
	calls := assemblyHerdrSocket(t, session)
	fence, err := c.hosts.auth.Fence(ctx, "local")
	if err != nil || fence == nil {
		t.Fatalf("live local fence: %v (%v)", fence, err)
	}
	prompter, ok := c.rt.HerdrPort.(sendwire.AgentPrompter)
	if !ok {
		t.Fatal("live herdr port has no AgentPrompt")
	}
	if err := prompter.AgentPrompt(ctx, *fence, ports.SessionID(session), "fixture", "fixture text", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	call := receivedAssemblyHerdrCall(t, calls, "agent.prompt")
	var params struct {
		Target string `json:"target"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(call.Params, &params); err != nil || params.Target != "fixture" || params.Text != "fixture text" {
		t.Fatalf("unexpected prompt params: %s (%v)", call.Params, err)
	}
}
