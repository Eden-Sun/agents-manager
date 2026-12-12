package runaux

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeAuthority struct {
	fence    *ports.HostFence
	err      error
	current  bool
	curErr   error
	lastFind ports.HostFence
}

func (f *fakeAuthority) PortMode() ports.Mode { return ports.ModeLive }

func (f *fakeAuthority) Fence(_ context.Context, _ ports.HostID) (*ports.HostFence, error) {
	return f.fence, f.err
}

func (f *fakeAuthority) IsCurrent(_ context.Context, fence ports.HostFence) (bool, error) {
	f.lastFind = fence
	return f.current, f.curErr
}

func (f *fakeAuthority) ClaimPublish(context.Context, ports.HostFence) (bool, error) {
	return false, nil
}

func (f *fakeAuthority) Home(context.Context, ports.HostFence) (string, error) { return "", nil }

type fakeNames []string

func (n fakeNames) Names() []string { return n }

func TestAuthorityHostTableFenceAnswersOnlyWhenTheAuthorityDoes(t *testing.T) {
	fence := ports.HostFence{HostID: "m4p", Generation: 3, Ticket: 9}
	tbl := AuthorityHostTable{Auth: &fakeAuthority{fence: &fence}, Hosts: fakeNames{}}
	got, ok := tbl.Fence(context.Background(), "m4p")
	if !ok || got != fence {
		t.Fatalf("got %+v %v", got, ok)
	}
	none := AuthorityHostTable{Auth: &fakeAuthority{}, Hosts: fakeNames{}}
	if _, ok := none.Fence(context.Background(), "gone"); ok {
		t.Fatal("a host the authority does not know must not yield a fence")
	}
	broken := AuthorityHostTable{Auth: &fakeAuthority{err: errors.New("boom")}, Hosts: fakeNames{}}
	if _, ok := broken.Fence(context.Background(), "m4p"); ok {
		t.Fatal("an authority error must read as no fence")
	}
}

func TestAuthorityHostTableIsCurrentFailsClosed(t *testing.T) {
	fence := ports.HostFence{HostID: "m4p", Generation: 3}
	cur := &fakeAuthority{current: true}
	if !(AuthorityHostTable{Auth: cur}).IsCurrent(context.Background(), fence) || cur.lastFind != fence {
		t.Fatal("a current fence must pass through")
	}
	if (AuthorityHostTable{Auth: &fakeAuthority{current: true, curErr: errors.New("x")}}).IsCurrent(context.Background(), fence) {
		t.Fatal("an error must not count as current")
	}
}

func TestAuthorityHostTableNamesFollowTheCancelledContext(t *testing.T) {
	tbl := AuthorityHostTable{Auth: &fakeAuthority{}, Hosts: fakeNames{"local", "m4p"}}
	if got := tbl.Names(context.Background()); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := tbl.Names(ctx); got != nil {
		t.Fatalf("cancelled context must list nothing, got %v", got)
	}
}

type fakeEntries map[ports.HostID]hostexec.HostEntry

func (f fakeEntries) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	e, ok := f[host]
	return e, ok
}

func TestAuthorityHostTableRemotePathAnswersOnlyForTheSameGeneration(t *testing.T) {
	entries := fakeEntries{"m4p": {Cfg: hosts.HostCfg{RemotePath: "/opt/node/bin"}, Generation: 3}}
	tbl := AuthorityHostTable{Auth: &fakeAuthority{}, Hosts: fakeNames{}, Entries: entries}
	if p, ok := tbl.RemotePath(context.Background(), ports.HostFence{HostID: "m4p", Generation: 3}); !ok || p != "/opt/node/bin" {
		t.Fatalf("same generation: %q %v", p, ok)
	}
	if _, ok := tbl.RemotePath(context.Background(), ports.HostFence{HostID: "m4p", Generation: 2}); ok {
		t.Fatal("a fence from an old generation must not get the new host's path")
	}
	if _, ok := tbl.RemotePath(context.Background(), ports.HostFence{HostID: "gone", Generation: 3}); ok {
		t.Fatal("an unknown host must refuse")
	}
	if _, ok := (AuthorityHostTable{Auth: &fakeAuthority{}}).RemotePath(context.Background(), ports.HostFence{HostID: "m4p", Generation: 3}); ok {
		t.Fatal("no entries wired must refuse")
	}
}
