package hosts

import "testing"

func TestSSHTargetProblem(t *testing.T) {
	for _, bad := range []string{"", "-oProxyCommand=x", "user@-x", "gpu box", "gpu\nx", "gpu\x00"} {
		if SSHTargetProblem(bad) == "" {
			t.Fatalf("target %q must be refused", bad)
		}
	}
	for _, ok := range []string{"gpu", "user@gpu", "gpu.lan"} {
		if p := SSHTargetProblem(ok); p != "" {
			t.Fatalf("target %q refused: %s", ok, p)
		}
	}
}

func TestSSHOptsProblemWhitelist(t *testing.T) {
	bad := [][]string{
		{"-o", "ProxyCommand=x"},
		{"-oLocalCommand=x"},
		{"-o", "Include=/etc/x"},
		{"-o", "RemoteForward=1"},
		{"-p", "2222"},
		{"-J", "jump"},
		{"-F", "/tmp/cfg"},
		{"-o", "User root\x07"},
		{"-o", "ConnectTimeout"},
		{"-o", "ConnectTimeout=-5"},
		{"-i"},
		{"-i", "-evil"},
		{"-o"},
	}
	for _, opts := range bad {
		if SSHOptsProblem(opts) == "" {
			t.Fatalf("opts %q must be refused", opts)
		}
	}
	good := [][]string{
		nil,
		{"-o", "ConnectTimeout=5"},
		{"-oUser=root"},
		{"-o", "User root"},
		{"-i", "/keys/id"},
		{"-4", "-q", "-o", "StrictHostKeyChecking=accept-new"},
	}
	for _, opts := range good {
		if p := SSHOptsProblem(opts); p != "" {
			t.Fatalf("opts %q refused: %s", opts, p)
		}
	}
}

func TestSSHOptKeysFoldASCIIOnly(t *testing.T) {
	if why := SSHOptsProblem([]string{"-o", "CHECKHOSTIP=yes"}); why != "" {
		t.Fatalf("ASCII case rejected: %s", why)
	}
	if why := SSHOptsProblem([]string{"-o", "Chec\u212aHostIP=yes"}); why == "" {
		t.Fatal("Kelvin sign accepted as k")
	}
}
