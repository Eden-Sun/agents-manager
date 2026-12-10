//go:build unix

package mgr

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"
)

func TestMgrHelperForward(t *testing.T) {
	if os.Getenv("AM_MGR_HELPER") != "forward" {
		t.Skip("helper process only")
	}
	spec := strings.Split(os.Getenv("AM_MGR_FWD"), ":")
	if len(spec) != 4 {
		t.Fatalf("bad forward spec %q", os.Getenv("AM_MGR_FWD"))
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(spec[0], spec[1]))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("AM_MGR_READY"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			u, err := net.Dial("tcp", net.JoinHostPort(spec[2], spec[3]))
			if err != nil {
				return
			}
			defer u.Close()
			go func() {
				_, _ = io.Copy(u, c)
				_ = u.Close()
			}()
			_, _ = io.Copy(c, u)
		}()
	}
}
