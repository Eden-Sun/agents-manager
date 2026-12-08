package memproc

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func fakeProc(t *testing.T) *portstest.FakeLocalFS {
	t.Helper()
	return portstest.NewFakeLocalFS(portstest.NewCallLog())
}

func statLine(ppid int, comm string, rssPages int) string {
	return fmt.Sprintf("1 (%s) S %d 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 1 1000000 %d 0 0\n", comm, ppid, rssPages)
}

func seedProc(fs *portstest.FakeLocalFS, pid int, ppid int, comm string, rssPages int, cmdline, environ string) {
	base := fmt.Sprintf("/proc/%d", pid)
	fs.Seed(base+"/stat", []byte(statLine(ppid, comm, rssPages)), 0o444)
	fs.Seed(base+"/cmdline", []byte(cmdline), 0o444)
	fs.Seed(base+"/environ", []byte(environ), 0o444)
}

const tcpHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func tcpLine(i int, local, remote, st string, inode uint64) string {
	return fmt.Sprintf("%4d: %s %s %s 00000000:00000000 00:00000000 00000000  1000        0 %d 1 0000000000000000 100 0 0 10 0\n", i, local, remote, st, inode)
}

func TestProcFSSubtreeFollowsTheShellsDescendantsInBFSOrder(t *testing.T) {
	fs := fakeProc(t)
	seedProc(fs, 100, 1, "bash", 100, "/bin/bash\x00-l\x00", "A=1\x00")
	seedProc(fs, 101, 100, "claude", 250, "claude\x00--resume\x00", "")
	seedProc(fs, 102, 101, "node", 10, "", "HERDR_PANE_ID=w1:p1\x00")
	seedProc(fs, 200, 1, "other", 5, "other\x00", "B=2\x00")
	fs.Seed("/proc/version", []byte("Linux"), 0o444)

	out, ok, err := (&ProcFS{FS: fs}).ShellTree(context.Background(), 100)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	want := "100 1 400 /bin/bash -l\n" +
		"101 100 1000 claude --resume\n" +
		"102 101 40 [node]\n" +
		"---AM-START---\n---AM-ENV---\n---AM-LINUX-ENV---\n" +
		"100 NUL:" + base64.StdEncoding.EncodeToString([]byte("A=1\x00")) + "\n" +
		"102 NUL:" + base64.StdEncoding.EncodeToString([]byte("HERDR_PANE_ID=w1:p1\x00")) + "\n"
	if out != want {
		t.Fatalf("subtree\n got: %q\nwant: %q", out, want)
	}
	tree, envSection := splitSections(out)
	if got := parsePs(tree); len(got) != 3 {
		t.Fatalf("the shared ps parser must read the three members: %+v", got)
	}
	if envs := parseEnv(envSection); len(envs) != 2 {
		t.Fatalf("the shared env parser must read the two non-empty environments: %v", envs)
	}
}

func TestProcFSShellOutsideProcIsNotFound(t *testing.T) {
	fs := fakeProc(t)
	seedProc(fs, 100, 1, "bash", 1, "bash\x00", "")
	_, ok, err := (&ProcFS{FS: fs}).ShellTree(context.Background(), 4242)
	if err != nil || ok {
		t.Fatalf("missing shell pid: ok=%v err=%v", ok, err)
	}
}

func seedListeners(fs *portstest.FakeLocalFS) {
	fs.Seed("/proc/net/tcp", []byte(tcpHeader+
		tcpLine(0, "0100007F:1F90", "00000000:0000", "0A", 5001)+
		tcpLine(1, "0100007F:0BB8", "0100007F:D000", "01", 5005)+
		tcpLine(2, "00000000:0BB8", "00000000:0000", "0A", 5003)), 0o444)
	fs.Seed("/proc/net/tcp6", []byte(tcpHeader+
		tcpLine(0, "00000000000000000000000001000000:0050", "00000000000000000000000000000000:0000", "0A", 5002)), 0o444)
	seedProc(fs, 100, 1, "bash", 1, "bash\x00", "")
	seedProc(fs, 101, 100, "node", 1, "node\x00", "")
	seedProc(fs, 200, 1, "other", 1, "other\x00", "")
	if err := fs.Symlink("socket:[5001]", "/proc/100/fd/3"); err != nil {
		panic(err)
	}
	if err := fs.Symlink("/dev/null", "/proc/100/fd/0"); err != nil {
		panic(err)
	}
	if err := fs.Symlink("socket:[5003]", "/proc/101/fd/4"); err != nil {
		panic(err)
	}
	if err := fs.Symlink("socket:[5002]", "/proc/200/fd/5"); err != nil {
		panic(err)
	}
}

func TestProcFSListenMatchesTheKernelTablesPerPID(t *testing.T) {
	fs := fakeProc(t)
	seedListeners(fs)
	p := &ProcFS{FS: fs}
	out, err := p.Listen(context.Background(), []int32{100, 101})
	if err != nil {
		t.Fatal(err)
	}
	if want := "p100\nn127.0.0.1:8080\np101\nn*:3000\n"; out != want {
		t.Fatalf("listen(100,101)\n got: %q\nwant: %q", out, want)
	}
	all, err := p.Listen(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "p100\nn127.0.0.1:8080\np101\nn*:3000\np200\nn[::1]:80\n"; all != want {
		t.Fatalf("listen(all)\n got: %q\nwant: %q", all, want)
	}
	got := parseLsof(all)
	if fmt.Sprint(got[100], got[101], got[200]) != "[8080] [3000] [80]" {
		t.Fatalf("parseLsof: %v", got)
	}
}

func TestProcFSListenWithoutAnyListenerIsEmpty(t *testing.T) {
	fs := fakeProc(t)
	seedProc(fs, 100, 1, "bash", 1, "bash\x00", "")
	out, err := (&ProcFS{FS: fs}).Listen(context.Background(), []int32{100})
	if err != nil || out != "" {
		t.Fatalf("no tables: out=%q err=%v", out, err)
	}
}

func TestEndpointFormatsLikeTheRustProbe(t *testing.T) {
	cases := []struct {
		field string
		v6    bool
		want  string
	}{
		{"0100007F:1F90", false, "127.0.0.1:8080"},
		{"00000000:0BB8", false, "*:3000"},
		{"00000000000000000000000001000000:0050", true, "[::1]:80"},
		{"00000000000000000000000000000000:0050", true, "*:80"},
		{"0000000000000000FFFF000004030201:01BB", true, "[::ffff:1.2.3.4]:443"},
	}
	for _, c := range cases {
		got, ok := endpoint(c.field, c.v6)
		if !ok || got != c.want {
			t.Fatalf("endpoint(%q, v6=%v) = %q ok=%v, want %q", c.field, c.v6, got, ok, c.want)
		}
	}
	if _, ok := endpoint("0100007F", false); ok {
		t.Fatal("a field without a port must be dropped")
	}
	if _, ok := endpoint("0100007F:1F90", true); ok {
		t.Fatal("a short v4 address in a v6 table must be dropped")
	}
}

func TestSocketTargetsAreOnlySocketInodes(t *testing.T) {
	if ino, ok := socketInode("socket:[123]"); !ok || ino != 123 {
		t.Fatalf("socket target: %d %v", ino, ok)
	}
	for _, bad := range []string{"/dev/null", "pipe:[1]", "socket:[x]", "socket:[1"} {
		if _, ok := socketInode(bad); ok {
			t.Fatalf("%q is not a socket inode", bad)
		}
	}
}
