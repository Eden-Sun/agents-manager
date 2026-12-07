package herdr

import "testing"

func TestSummaryReportsServerProtocolAndCLI(t *testing.T) {
	v := Summary(&Pong{Version: "0.9.1", Protocol: 22}, strPtr("herdr 0.9.1"))
	if v.ServerVersion == nil || *v.ServerVersion != "0.9.1" {
		t.Fatalf("server_version = %v", v.ServerVersion)
	}
	if v.Protocol == nil || *v.Protocol != 22 {
		t.Fatalf("protocol = %v", v.Protocol)
	}
	if v.ProtocolSupported == nil || !*v.ProtocolSupported {
		t.Fatalf("protocol_supported = %v", v.ProtocolSupported)
	}
	if v.CLIVersion == nil || *v.CLIVersion != "0.9.1" {
		t.Fatalf("cli_version = %v", v.CLIVersion)
	}
	if v.Mismatch {
		t.Fatal("same versions must not be a mismatch")
	}
}

func TestCLIAheadOfServerIsAMismatch(t *testing.T) {
	v := Summary(&Pong{Version: "0.8.2", Protocol: 20}, strPtr("herdr 0.9.1"))
	if !v.Mismatch {
		t.Fatal("cli ahead of server must be a mismatch")
	}
	if *v.ServerVersion != "0.8.2" || *v.CLIVersion != "0.9.1" {
		t.Fatalf("versions = %s / %s", *v.ServerVersion, *v.CLIVersion)
	}
}

func TestUnknownIsNullNotAGuess(t *testing.T) {
	v := Summary(nil, nil)
	if v.ServerVersion != nil || v.Protocol != nil || v.CLIVersion != nil || v.ProtocolSupported != nil {
		t.Fatalf("unknown fields must be nil: %+v", v)
	}
	if v.Mismatch {
		t.Fatal("knowing only one side is not a mismatch")
	}
	only := Summary(nil, strPtr("herdr 0.9.1"))
	if only.Mismatch || only.CLIVersion == nil || *only.CLIVersion != "0.9.1" {
		t.Fatalf("cli only = %+v", only)
	}
	if v := Summary(&Pong{Version: "0.9.1", Protocol: 22}, strPtr("garbage")); v.CLIVersion != nil {
		t.Fatalf("unreadable cli version must be nil, got %s", *v.CLIVersion)
	}
}

func TestAnUnverifiedProtocolIsFlagged(t *testing.T) {
	v := Summary(&Pong{Version: "0.9.2", Protocol: 23}, nil)
	if v.ProtocolSupported == nil || *v.ProtocolSupported {
		t.Fatalf("protocol 23 must be flagged unsupported, got %v", v.ProtocolSupported)
	}
}

func TestCLIVersionStringFindsTheVersionTokenAnywhere(t *testing.T) {
	cases := []struct {
		line, want string
		ok         bool
	}{
		{"herdr 0.8.2", "0.8.2", true},
		{"herdr.exe 0.9.1 (build 2026.09.10)", "0.9.1", true},
		{"claude.real 2.1.278", "2.1.278", true},
		{"2.1.278 (Claude Code)", "2.1.278", true},
		{"codex-cli", "", false},
		{"garbage", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := CLIVersionString(c.line)
		if got != c.want || ok != c.ok {
			t.Fatalf("%q: got (%q, %v), want (%q, %v)", c.line, got, ok, c.want, c.ok)
		}
	}
}
