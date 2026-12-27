package stop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type shell struct {
	ports.HostExecPort
	ran  []string
	dir  string
	fail bool
}

func (s *shell) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	s.ran = append(s.ran, script)
	if s.fail {
		return ports.ExecResult{}, errors.New("ssh: connection refused")
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-s")
	cmd.Stdin, cmd.Dir = strings.NewReader(script), s.dir
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return ports.ExecResult{Stdout: out.String(), Stderr: errs.String(), ExitCode: exit.ExitCode()}, nil
	}
	return ports.ExecResult{Stdout: out.String(), Stderr: errs.String()}, err
}

type remoteHome struct {
	home    string
	unknown bool
}

func (r remoteHome) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	if r.unknown {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}
func (r remoteHome) Home(context.Context, ports.HostFence) (string, error) { return r.home, nil }

type remoteTrashPort struct {
	listTrash
	shared  bool
	records []string
}

func (t *remoteTrashPort) AttachmentsDir(bot ports.BotID) string           { return "/att/" + bot }
func (t *remoteTrashPort) IsSharedHost(context.Context, ports.HostID) bool { return t.shared }
func (t *remoteTrashPort) RecordRemotePurge(_ context.Context, bot ports.BotID, host ports.HostID, ok bool, why string) {
	t.records = append(t.records, bot+"@"+host+":"+strconv.FormatBool(ok)+":"+why)
}

type remoteFixture struct {
	p          *Purger
	sh         *shell
	trash      *remoteTrashPort
	home, root string
}

func remoteAt(t *testing.T, home string) *remoteFixture {
	t.Helper()
	sh, trash := &shell{dir: t.TempDir()}, &remoteTrashPort{}
	return &remoteFixture{
		p:     &Purger{Trash: trash, Remote: remoteHome{home: home}, Exec: sh, Clock: portstest.NewFakeClock(1700000000000)},
		sh:    sh,
		trash: trash,
		home:  home,
		root:  home + "/.config/agents-manager",
	}
}

func (f *remoteFixture) purge(bot string) bool {
	return f.p.PurgeBotDir(context.Background(), bot, "m4p")
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func kept(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestARemoteBotDirIsMovedToTheTrashAndNothingElse(t *testing.T) {
	f := remoteAt(t, t.TempDir())
	write(t, f.root+"/bots/b1/spool/ev.json", "pending")
	write(t, f.root+"/bots/b2/keep", "other bot")
	if !f.purge("b1") {
		t.Fatal(f.trash.records)
	}
	kept(t, f.root+"/bots-trash/b1.1700000000000/spool/ev.json")
	kept(t, f.root+"/bots/b2/keep")
	if _, err := os.Stat(f.root + "/bots/b1"); !os.IsNotExist(err) {
		t.Fatal("still there", err)
	}
	if !f.purge("b1") || strings.Join(f.trash.records, ",") != "b1@m4p:true:,b1@m4p:true:" {
		t.Fatal("an already purged bot succeeds again", f.trash.records)
	}
}

func TestARemoteHomeWithShellMetacharactersIsQuoted(t *testing.T) {
	home := t.TempDir() + `/it's a $(touch pwned); "x" *`
	f := remoteAt(t, home)
	write(t, f.root+"/bots/b1/keep", "mine")
	if !f.purge("b1") {
		t.Fatal(f.trash.records)
	}
	kept(t, f.root+"/bots-trash/b1.1700000000000/keep")
	if _, err := os.Stat(f.sh.dir + "/pwned"); !os.IsNotExist(err) {
		t.Fatal("the path was executed")
	}
}

func TestIDsThatCouldLeaveTheBotDirectoryNeverReachTheShell(t *testing.T) {
	f := remoteAt(t, t.TempDir())
	write(t, f.root+"/bots/b1/keep", "mine")
	for _, id := range []string{"", ".", "..", "../..", "b1/..", "/", "a b", "x;rm", "*"} {
		if f.purge(id) || f.p.moveRemoteBotDir(context.Background(), ports.HostFence{HostID: "m4p"}, id) == nil {
			t.Fatal(id)
		}
	}
	if len(f.sh.ran) != 0 {
		t.Fatal(f.sh.ran)
	}
	kept(t, f.root+"/bots/b1/keep")
}

func TestAnEmptyRelativeOrRootRemoteHomeIsRefused(t *testing.T) {
	empty := remoteAt(t, "")
	if empty.purge("b1") || len(empty.sh.ran) != 0 || !strings.Contains(empty.trash.records[0], "false:remote $HOME is empty") {
		t.Fatal(empty.trash.records)
	}
	relative := remoteAt(t, "rel")
	write(t, relative.sh.dir+"/rel/.config/agents-manager/bots/b1/keep", "mine")
	if relative.purge("b1") || !strings.Contains(relative.trash.records[0], "AM_UNTRUSTED") {
		t.Fatal(relative.trash.records)
	}
	kept(t, relative.sh.dir+"/rel/.config/agents-manager/bots/b1/keep")
	dir := t.TempDir()
	write(t, dir+"/bots/b1/keep", "mine")
	for _, rootHome := range []string{"/", "//", "///", "/.", "/./", "/.."} {
		script := remoteMoveScript(rootHome, strings.TrimPrefix(dir, "/"), "b1", "b1.1")
		out, err := (&shell{dir: t.TempDir()}).Exec(context.Background(), ports.HostFence{}, script, nil)
		if err != nil || !strings.Contains(out.Stdout, "AM_UNTRUSTED") {
			t.Fatalf("root home %q is not trusted: out=%+v err=%v", rootHome, out, err)
		}
		kept(t, dir+"/bots/b1/keep")
	}
}

func TestASymlinkedTrashRootOrParentNeverReceivesABotDir(t *testing.T) {
	for _, link := range []string{".config/agents-manager/bots-trash", ".config"} {
		home, outside := t.TempDir(), t.TempDir()
		f := remoteAt(t, home)
		real := f.root + "/bots/b1/keep"
		if link == ".config" {
			real = outside + "/agents-manager/bots/b1/keep"
		}
		write(t, real, "mine")
		if err := os.Symlink(outside, home+"/"+link); err != nil {
			t.Fatal(err)
		}
		if f.purge("b1") || !strings.Contains(f.trash.records[0], "AM_UNTRUSTED") {
			t.Fatal(link, f.trash.records)
		}
		kept(t, real)
		if got, _ := filepath.Glob(outside + "/b1.*"); len(got) != 0 {
			t.Fatal(link, got)
		}
	}
}

func TestASymlinkedBotDirMovesTheLinkNotItsTarget(t *testing.T) {
	f := remoteAt(t, t.TempDir())
	outside := t.TempDir()
	write(t, outside+"/keep", "outside")
	if err := errors.Join(os.MkdirAll(f.root+"/bots", 0o700), os.Symlink(outside, f.root+"/bots/b1")); err != nil {
		t.Fatal(err)
	}
	if !f.purge("b1") {
		t.Fatal(f.trash.records)
	}
	kept(t, outside+"/keep")
}

func TestASharedUnknownOrUnreachableHostKeepsTheDirectory(t *testing.T) {
	f := remoteAt(t, t.TempDir())
	write(t, f.root+"/bots/b1/keep", "mine")
	f.trash.shared = true
	if f.purge("b1") || len(f.sh.ran) != 0 || len(f.trash.records) != 0 {
		t.Fatal("shared host", f.trash.records)
	}
	f.trash.shared = false
	f.p.Remote = remoteHome{unknown: true}
	if f.purge("b1") || len(f.sh.ran) != 0 || f.trash.records[0] != "b1@m4p:false:unknown host" {
		t.Fatal("unknown host", f.trash.records)
	}
	f.p.Remote, f.sh.fail = remoteHome{home: f.home}, true
	if f.purge("b1") || !strings.Contains(f.trash.records[1], "false:ssh: connection refused") {
		t.Fatal("a failed move stays owed", f.trash.records)
	}
	kept(t, f.root+"/bots/b1/keep")
}
