package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type remotePrivAuth struct{}

func (remotePrivAuth) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}
func (remotePrivAuth) IsCurrent(context.Context, ports.HostFence) (bool, error) { return true, nil }
func (remotePrivAuth) Home(context.Context, ports.HostFence) (string, error)    { return "/home/bot", nil }
func (remotePrivAuth) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 7}, nil
}

type remotePrivIO struct {
	scripts []string
	stdins  [][]byte
	after   func()
	data    []byte
}

func (f *remotePrivIO) Exec(_ context.Context, _ ports.HostFence, script string, stdin []byte, _ time.Duration) ([]byte, error) {
	f.scripts = append(f.scripts, script)
	f.stdins = append(f.stdins, append([]byte(nil), stdin...))
	if f.after != nil {
		f.after()
	}
	if string(stdin) == fmt.Sprintf("%x\n", sha256.Sum256(f.data)) {
		return []byte("committed"), nil
	}
	return nil, nil
}

func (f *remotePrivIO) Stream(context.Context, ports.HostFence, string, []byte) (io.ReadCloser, error) {
	return nil, io.ErrUnexpectedEOF
}

type remotePrivLinks struct{}

func (remotePrivLinks) Connected(string) bool    { return true }
func (remotePrivLinks) RemotePath(string) string { return "/srv/am" }

func TestLiveRemoteClaudeSettingsAreWrittenThroughFencedConnection(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	data := []byte(`{"hooks":{"secret-token":"s3cr3t-value"}}`)
	tr := &remotePrivIO{data: data}
	c.share.conns.Auth = remotePrivAuth{}
	c.share.conns.IO = tr
	c.share.conns.Links = remotePrivLinks{}
	write := c.lcRun.peers.WriteRemotePrivateFile
	if write == nil {
		t.Fatal("lifecycle Peers.WriteRemotePrivateFile is unset in live: remote claude settings cannot be written")
	}
	if err := write(context.Background(), ports.HostFence{HostID: "remote-a"}, "/srv/am/bots/b1", "claude-settings.json", data); err != nil {
		t.Fatal(err)
	}
	if len(tr.scripts) != 2 {
		t.Fatalf("exec calls = %d, want 2", len(tr.scripts))
	}
	if strings.Contains(strings.Join(tr.scripts, ""), "s3cr3t-value") {
		t.Fatal("settings content leaked into the remote script (argv)")
	}
	if !strings.Contains(string(tr.stdins[0]), "s3cr3t-value") {
		t.Fatal("settings content was not sent on stdin")
	}
	if !strings.Contains(tr.scripts[0], "chmod 600") || !strings.Contains(tr.scripts[1], "mv -f") {
		t.Fatal("remote write is not the private-mode atomic temp+rename path")
	}
}

func TestShadowRemotePrivateFileWriteMakesNoExternalCall(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	tr := &remotePrivIO{data: []byte("{}")}
	c.share.conns.Auth = remotePrivAuth{}
	c.share.conns.IO = tr
	c.share.conns.Links = remotePrivLinks{}
	c.rt.Mode = ports.ModeReplay
	if err := c.writeRemotePrivateFile(context.Background(), ports.HostFence{HostID: "remote-a"}, "/d", "claude-settings.json", []byte("{}")); err == nil {
		t.Fatal("shadow mode must refuse the remote write")
	}
	if len(tr.scripts) != 0 {
		t.Fatalf("shadow mode made %d external calls", len(tr.scripts))
	}
}

type changingRemote struct {
	remotePrivAuth
	remotePrivLinks
	current, online bool
}

func (r *changingRemote) Connected(string) bool { return r.online }
func (r *changingRemote) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	if !r.current {
		return false, nil
	}
	return true, fn(ctx)
}

type failedRemote struct{ remotePrivIO }

func (f failedRemote) Exec(_ context.Context, _ ports.HostFence, _ string, data []byte, _ time.Duration) ([]byte, error) {
	return nil, errors.New(string(data))
}

func TestLiveRemotePrivatePublishRequiresOriginalConnection(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	write := c.lcRun.peers.WriteRemotePrivateFile
	invoke := func() error {
		return write(context.Background(), ports.HostFence{HostID: "remote-a", Generation: 7}, "/srv/test", "claude-settings.json", []byte("fixture-value"))
	}
	for _, change := range []string{"offline", "replaced", "error"} {
		t.Run(change, func(t *testing.T) {
			r := &changingRemote{current: true, online: true}
			c.share.conns.Auth = r
			c.share.conns.Links = r
			tr := &remotePrivIO{after: func() { r.online = change != "offline"; r.current = change != "replaced" }}
			c.share.conns.IO = tr
			if change == "error" {
				c.share.conns.IO = &failedRemote{}
			}
			if err := invoke(); err != admin.ErrUnavailable {
				t.Fatal("expected fixed failure")
			}
			if change != "error" && (len(tr.scripts) != 1 || strings.Contains(tr.scripts[0], "mv -f")) {
				t.Fatal("settings may be published after loss of authority")
			}
		})
	}
}
