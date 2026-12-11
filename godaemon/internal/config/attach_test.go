package config

import "testing"

func TestAttachCommandMatchesRustAttachCommands(t *testing.T) {
	host := func(port uint16) *HostCfg {
		return &HostCfg{Name: "mac", SSH: "mac_builder@100.64.0.2", SSHPort: port, HerdrSession: "agents-manager"}
	}
	cases := []struct {
		host *HostCfg
		want string
	}{
		{nil, "herdr --session am-v40"},
		{host(22), "herdr --remote mac_builder@100.64.0.2 --session agents-manager"},
		{host(2222), "herdr --remote ssh://mac_builder@100.64.0.2:2222 --session agents-manager"},
	}
	for _, c := range cases {
		local := "am-v40"
		if c.host != nil {
			local = "x"
		}
		if got := AttachCommand(c.host, local); got != c.want {
			t.Errorf("AttachCommand = %q, want %q", got, c.want)
		}
	}
}
