package config

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestClaudeAPIDefaultsWhenSectionAbsent(t *testing.T) {
	cfg, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	got := configToSnapshot(cfg).ClaudeAPI
	want := ports.ClaudeAPIConfig{KeyFile: ports.DefaultClaudeAPIKeyFile, Endpoint: ports.DefaultClaudeAPIEndpoint, TimeoutMS: ports.DefaultClaudeAPITimeoutMS}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestClaudeAPISectionIsRead(t *testing.T) {
	cfg, err := Parse([]byte("[claude_api]\nenabled = true\nkey_file = \"/k/key\"\nendpoint = \"https://api.anthropic.com/v1/messages\"\ntimeout_ms = 5000\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := configToSnapshot(cfg).ClaudeAPI
	want := ports.ClaudeAPIConfig{Enabled: true, KeyFile: "/k/key", Endpoint: ports.DefaultClaudeAPIEndpoint, TimeoutMS: 5000}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestAnInsecureStoredEndpointStillLoadsSoTheDaemonStarts(t *testing.T) {
	cfg, err := Parse([]byte("[claude_api]\nenabled = true\nkey_file = \"/k/key\"\nendpoint = \"http://gateway.example.test/v1/messages\"\n"))
	if err != nil {
		t.Fatalf("an http endpoint must not stop the daemon from starting: %v", err)
	}
	if cfg.ClaudeAPI.Endpoint != "http://gateway.example.test/v1/messages" {
		t.Fatalf("endpoint = %q", cfg.ClaudeAPI.Endpoint)
	}
}
