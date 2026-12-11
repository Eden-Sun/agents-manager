package config

import "testing"

func attachHost(port uint16) *HostCfg {
	return &HostCfg{Name: "mac_builder", SSH: "mac_builder@100.64.0.2", SSHPort: port, HerdrSession: "agents-manager"}
}

func TestAttachCommandMatchesRustAttachCommands(t *testing.T) {
	cases := []struct {
		host  *HostCfg
		local string
		want  string
	}{
		{nil, "am-v40", "herdr --session am-v40"},
		{nil, "am-other", "herdr --session am-other"},
		{attachHost(22), "x", "herdr --remote mac_builder@100.64.0.2 --session agents-manager"},
		{attachHost(2222), "x", "herdr --remote ssh://mac_builder@100.64.0.2:2222 --session agents-manager"},
	}
	for _, c := range cases {
		if got := AttachCommand(c.host, c.local); got != c.want {
			t.Errorf("AttachCommand(%+v, %q) = %q, want %q", c.host, c.local, got, c.want)
		}
	}
}

func TestAttachCommandUsesThePlainRemoteFormWhenSSHPortIsOmitted(t *testing.T) {
	cfg, err := Parse([]byte("[[hosts]]\nname = \"mac_builder\"\nssh = \"mac_builder@100.64.0.2\"\nherdr_session = \"agents-manager\"\nremote_path = \"/x\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Hosts) != 1 {
		t.Fatalf("hosts = %d", len(cfg.Hosts))
	}
	if got, want := AttachCommand(&cfg.Hosts[0], "am"), "herdr --remote mac_builder@100.64.0.2 --session agents-manager"; got != want {
		t.Fatalf("AttachCommand = %q, want %q", got, want)
	}
}
