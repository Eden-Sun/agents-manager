package main

import (
	"context"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const s13Home = "/test-home"
const s13Root = s13Home + "/.config/agents-manager"
const s13Bot = "shared-bot"
const s13Millis = 1797033600000

type s13Command struct {
	kind, live, trash, name string
	fence                   ports.HostFence
}

type s13RemoteFS struct {
	*portstest.FakeHostExecPort
	dirs  map[string]string
	calls []s13Command
}

func s13Variable(script, name string) string {
	for _, line := range strings.Split(script, "\n") {
		if raw, ok := strings.CutPrefix(line, name+"='"); ok {
			return strings.TrimSuffix(raw, "'")
		}
	}
	return ""
}

func (f *s13RemoteFS) Exec(_ context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	if stdin != nil {
		return ports.ExecResult{}, fmt.Errorf("unexpected stdin: %q", stdin)
	}
	cmd := s13Command{
		fence: fence, live: s13Variable(script, "D"), trash: s13Variable(script, "T"), name: s13Variable(script, "NAME"),
	}
	var out string
	switch {
	case strings.Contains(script, "AM_IDS_END"):
		cmd.kind = "list"
		if _, ok := f.dirs[cmd.trash+"/"+s13Bot+".1000"]; ok {
			out = "AM_ID " + s13Bot + "\n"
		}
		out += "AM_IDS_END\n"
	case strings.Contains(script, "AM_TRASH_GC"):
		cmd.kind = "gc"
		old := cmd.trash + "/" + s13Bot + ".1000"
		if _, ok := f.dirs[old]; ok && slices.Contains(strings.Fields(s13Variable(script, "KNOWN")), s13Bot) {
			delete(f.dirs, old)
			out = "AM_TRASH_GC 1 0 0\n"
		} else {
			out = "AM_TRASH_GC 0 0 0\n"
		}
	case strings.Contains(script, "AM_TRASHED"):
		cmd.kind = "move"
		if body, ok := f.dirs[cmd.live]; ok {
			delete(f.dirs, cmd.live)
			f.dirs[cmd.trash+"/"+cmd.name] = body
			out = "AM_TRASHED\n"
		} else {
			out = "AM_NOTHING\n"
		}
	default:
		return ports.ExecResult{}, fmt.Errorf("unexpected remote command %q", script)
	}
	f.calls = append(f.calls, cmd)
	return ports.ExecResult{Stdout: out}, nil
}

func s13Core(t *testing.T, exec ports.HostExecPort) (*core, ports.HostFence) {
	t.Helper()
	saved := domains
	defer func() { domains = saved }()
	i := slices.IndexFunc(saved, func(d domain) bool { return d.name == "lifecycle_run" })
	domains = slices.Insert(slices.Clone(saved), i, domain{"s13 test ports", func(c *core) error {
		c.rt.Clock = portstest.NewFakeClock(s13Millis)
		c.rt.HostExec = exec
		return nil
	}})
	c := shadowCore(t, nil)
	c.hosts.auth.Apply([]hosts.HostCfg{{Name: "remote", SSH: "unused", HerdrSession: "session"}})
	ctx := context.Background()
	fence, err := c.hosts.auth.Fence(ctx, "remote")
	if err != nil || fence == nil {
		t.Fatalf("capture remote fence = %v, %v", fence, err)
	}
	if ok, err := c.hosts.auth.RecordSession(ctx, *fence, s13Home, netip.Addr{}); err != nil || !ok {
		t.Fatalf("record fake remote home = %t, %v", ok, err)
	}
	current, err := c.hosts.auth.CurrentFence(ctx, "remote")
	if err != nil || current == nil {
		t.Fatalf("current fence = %v, %v", current, err)
	}
	const seed = `
INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/p','p','remote','2026-12-01T00:00:00Z');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at)
VALUES ('shared-bot','p','deleted','claude','token','2026-12-01T00:00:00Z');
UPDATE bots SET deleted_at='2026-12-01T01:00:00Z' WHERE id='shared-bot';
`
	l12Exec(t, c, seed)
	return c, *current
}

func TestS13EachInstanceSweepsOnlyItsOwnRemoteBotDirectoryAndTrash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("remote purge speaks POSIX shell quoting to SSH hosts; SSH hosts are unsupported on Windows (WP7a)")
	}
	f := &s13RemoteFS{FakeHostExecPort: portstest.NewFakeHostExecPort(portstest.NewCallLog()), dirs: map[string]string{}}
	first, firstFence := s13Core(t, f)
	second, secondFence := s13Core(t, f)
	if first.instance == "" || second.instance == "" || first.instance == second.instance {
		t.Fatalf("shadow instance names = %q and %q", first.instance, second.instance)
	}
	firstRoot := s13Root + "/instances/" + first.instance
	secondRoot := s13Root + "/instances/" + second.instance
	for _, root := range []string{s13Root, firstRoot, secondRoot} {
		f.dirs[root+"/bots/"+s13Bot] = root + " live"
		f.dirs[root+"/bots-trash/"+s13Bot+".1000"] = root + " expired"
	}
	ctx := context.Background()
	wantName := s13Bot + "." + strconv.FormatInt(s13Millis, 10)
	for _, tc := range []struct {
		name  string
		core  *core
		root  string
		fence ports.HostFence
	}{
		{"FirstInstance", first, firstRoot, firstFence},
		{"SecondInstance", second, secondRoot, secondFence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.calls)
			got, kept := tc.core.run.remotePurge.Sweep(ctx, "remote")
			if got != 1 || kept != 0 {
				t.Fatalf("remote sweep = %d purged, %d kept, calls = %+v", got, kept, f.calls[before:])
			}
			trash := tc.root + "/bots-trash"
			want := []s13Command{
				{kind: "list", trash: trash, fence: tc.fence},
				{kind: "gc", trash: trash, fence: tc.fence},
				{kind: "move", live: tc.root + "/bots/" + s13Bot, trash: trash, name: wantName, fence: tc.fence},
			}
			if !slices.Equal(f.calls[before:], want) {
				t.Fatalf("remote commands = %+v, want %+v", f.calls[before:], want)
			}
			if f.dirs[tc.root+"/bots/"+s13Bot] != "" || f.dirs[trash+"/"+s13Bot+".1000"] != "" || f.dirs[trash+"/"+wantName] != tc.root+" live" {
				t.Fatalf("wrong directories moved or expired: %v", f.dirs)
			}
			l12Want(t, "purge mark", l12Rows(t, tc.core, "SELECT bot_id||'/'||host FROM remote_bot_dir_purges WHERE purged_at IS NOT NULL"), s13Bot+"/remote")
			if tc.core == first && (f.dirs[secondRoot+"/bots/"+s13Bot] != secondRoot+" live" ||
				f.dirs[secondRoot+"/bots-trash/"+s13Bot+".1000"] != secondRoot+" expired") {
				t.Fatalf("first sweep changed the other instance: %v", f.dirs)
			}
			if f.dirs[s13Root+"/bots/"+s13Bot] != s13Root+" live" ||
				f.dirs[s13Root+"/bots-trash/"+s13Bot+".1000"] != s13Root+" expired" {
				t.Fatalf("shadow sweep changed the default instance: %v", f.dirs)
			}
		})
	}
}
