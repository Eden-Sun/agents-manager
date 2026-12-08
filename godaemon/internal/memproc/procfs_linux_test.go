//go:build linux

package memproc

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestProcFSSeesARealListenerOfThisProcess(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	pid := int32(os.Getpid())
	ctx := context.Background()
	p := &ProcFS{FS: localfs.New()}

	out, err := p.Listen(ctx, []int32{pid})
	if err != nil {
		t.Fatal(err)
	}
	if got := parseLsof(out)[pid]; len(got) != 1 || got[0] != port {
		t.Fatalf("listener %d of pid %d not found in the real /proc: %q", port, pid, out)
	}

	tree, ok, err := p.ShellTree(ctx, pid)
	if err != nil || !ok {
		t.Fatalf("real shell tree: ok=%v err=%v", ok, err)
	}
	if !strings.Contains("\n"+tree, fmt.Sprintf("\n%d ", pid)) {
		t.Fatalf("own pid missing from its real subtree: %q", tree)
	}
}
