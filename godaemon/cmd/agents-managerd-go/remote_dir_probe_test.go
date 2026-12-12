package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projectrelocate"
)

type dirProbeIO struct {
	out     string
	scripts []string
}

func (d *dirProbeIO) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte, _ time.Duration) ([]byte, error) {
	d.scripts = append(d.scripts, script)
	return []byte(d.out), nil
}

func (d *dirProbeIO) Stream(context.Context, ports.HostFence, string, []byte) (io.ReadCloser, error) {
	return nil, io.ErrUnexpectedEOF
}

func TestLiveRelocatorRemoteDirProbeAnswersFromTheHost(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	tr := &dirProbeIO{out: "AM_DIR=1\nAM_HOME=/home/bot/\n"}
	c.share.conns.Auth = remotePrivAuth{}
	c.share.conns.IO = tr
	c.share.conns.Links = remotePrivLinks{}
	rel, ok := c.botsDomain.api.runtime.ProjRuntime.Relocator.(projectrelocate.Relocator)
	if !ok || rel.Remote == nil {
		t.Fatal("projectrelocate Relocator.Remote is unset in live: remote relocate returns not_wired")
	}
	isDir, home, err := rel.Remote.ProbeRemoteDir(context.Background(), "remote-a", "/srv/my project")
	if err != nil {
		t.Fatal(err)
	}
	if !isDir || home != "/home/bot" {
		t.Fatalf("probe = (%v, %q), want (true, /home/bot)", isDir, home)
	}
	if len(tr.scripts) != 1 || !strings.Contains(tr.scripts[0], "'/srv/my project'") {
		t.Fatalf("probe script does not quote the path: %v", tr.scripts)
	}
}
