//go:build unix

package mgr

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestASupersededRunLeavesItsSuccessorsMasterAlone(t *testing.T) {
	ssh := &countingSSH{mode: ports.ModeLive}
	slug := "sup" + strconv.FormatInt(time.Now().UnixNano()%1000000007, 36)
	m := &Manager{cfg: Config{SSH: ssh, Slug: slug, HasSlug: true}, runs: map[string]*run{}}
	dir := hosts.ShortDir(slug, true)
	if err := hosts.EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctl := m.ctlPath("h")
	if err := os.WriteFile(ctl, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := &run{name: "h", client: herdr.NewClient(m.localSockPath("h"))}
	cur := &run{name: "h", client: herdr.NewClient(m.localSockPath("h"))}
	m.runs["h"] = cur

	m.killMaster(old)
	if calls := ssh.calls(); len(calls) != 0 {
		t.Fatalf("a superseded run must not touch the shared control socket: %v", calls)
	}
	if _, err := os.Stat(ctl); err != nil {
		t.Fatalf("a superseded run removed its successor's control path: %v", err)
	}

	m.killMaster(cur)
	calls := ssh.calls()
	if len(calls) != 1 || !strings.Contains(calls[0], "-O exit") {
		t.Fatalf("the current run closes its own master: %v", calls)
	}
	if _, err := os.Stat(ctl); !os.IsNotExist(err) {
		t.Fatalf("the current run cleans its control path: %v", err)
	}
}
