package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"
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
	name    string
	data    []byte
}

func (f *remotePrivIO) Exec(_ context.Context, _ ports.HostFence, script string, stdin []byte, _ time.Duration) ([]byte, error) {
	f.scripts = append(f.scripts, script)
	f.stdins = append(f.stdins, append([]byte(nil), stdin...))
	sum := sha256.Sum256(f.data)
	res := f.name + "\t" + hex.EncodeToString(sum[:])
	return []byte(admin.RFSVersionTag + "\nHASH " + strconv.Itoa(len(res)) + "\n" + res + "\n" + admin.RFSDoneTag + "\n"), nil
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
	tr := &remotePrivIO{name: "claude-settings.json", data: data}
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
	if len(tr.scripts) != 1 {
		t.Fatalf("exec calls = %d, want 1", len(tr.scripts))
	}
	if strings.Contains(tr.scripts[0], "s3cr3t-value") {
		t.Fatal("settings content leaked into the remote script (argv)")
	}
	if !strings.Contains(string(tr.stdins[0]), "s3cr3t-value") {
		t.Fatal("settings content was not sent on stdin")
	}
	if !strings.Contains(tr.scripts[0], "chmod 600") || !strings.Contains(tr.scripts[0], "mv -f") {
		t.Fatal("remote write is not the private-mode atomic temp+rename path")
	}
}

func TestShadowRemotePrivateFileWriteMakesNoExternalCall(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	tr := &remotePrivIO{name: "claude-settings.json", data: []byte("{}")}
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
