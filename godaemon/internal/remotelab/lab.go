//go:build unix

package remotelab

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	Session  = "agents-manager"
	HostName = "lab"
)

type Lab struct {
	T       *testing.T
	Dir     string
	Home    string
	Bin     string
	Port    int
	SSHCfg  string
	Herdr   *FakeHerdr
	CLILog  string
	sshdCfg string

	mu    sync.Mutex
	sshd  *exec.Cmd
	sshdW chan struct{}
	log   bytes.Buffer
}

func (l *Lab) HostCfg() hosts.HostCfg {
	return hosts.HostCfg{
		Name:         HostName,
		SSH:          "127.0.0.1",
		SSHPort:      uint16(l.Port),
		SSHOpts:      []string{"-i", l.Dir + "/user", "-o", "IdentitiesOnly=yes", "-o", "UserKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=no", "-o", "LogLevel=ERROR"},
		HerdrSession: Session,
	}
}

func (l *Lab) HomePath(parts ...string) string {
	return filepath.Join(append([]string{l.Home}, parts...)...)
}

func (l *Lab) SocketPath() string {
	return l.HomePath(".config", "herdr", "sessions", Session, "herdr.sock")
}

func Start(t *testing.T) *Lab {
	t.Helper()
	for _, bin := range []string{"/usr/sbin/sshd", "ssh", "ssh-keygen", "sh"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "agmlab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l := &Lab{T: t, Dir: dir, Home: filepath.Join(dir, "home"), Bin: filepath.Join(dir, "home", "bin")}
	l.CLILog = filepath.Join(dir, "herdr-cli.log")
	for _, d := range []string{l.Home, l.Bin, filepath.Dir(l.SocketPath())} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"host", "user"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, k)).CombinedOutput(); err != nil {
			t.Skipf("ssh-keygen: %v %s", err, out)
		}
	}
	keys, err := os.ReadFile(filepath.Join(dir, "user.pub"))
	if err != nil {
		t.Fatal(err)
	}
	l.write("authorized_keys", string(keys), 0o600)
	l.write("wrap.sh", "#!/bin/sh\nHOME="+hosts.SHQuote(l.Home)+"\nPATH="+hosts.SHQuote(l.Bin)+":$PATH\nexport HOME PATH\ncd \"$HOME\" || exit 1\n[ -n \"$SSH_ORIGINAL_COMMAND\" ] || exit 0\nexec \"${SHELL:-/bin/sh}\" -c \"$SSH_ORIGINAL_COMMAND\"\n", 0o700)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Port = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	l.sshdCfg = l.write("sshd_config", "Port "+strconv.Itoa(l.Port)+"\nListenAddress 127.0.0.1\nHostKey "+dir+"/host\nAuthorizedKeysFile "+dir+"/authorized_keys\nStrictModes no\nUsePAM no\nPasswordAuthentication no\nPidFile none\nAllowStreamLocalForwarding yes\nForceCommand "+dir+"/wrap.sh\n", 0o600)
	l.SSHCfg = l.write("ssh_config", "Host labhost\n HostName 127.0.0.1\n Port "+strconv.Itoa(l.Port)+"\n IdentityFile "+dir+"/user\n IdentitiesOnly yes\n UserKnownHostsFile /dev/null\n StrictHostKeyChecking no\n LogLevel ERROR\n", 0o600)
	l.writeHerdrCLI()
	l.Herdr = NewFakeHerdr(t, l.SocketPath())
	t.Cleanup(func() { l.StopSSHD() })
	l.StartSSHD()
	return l
}

func (l *Lab) write(name, content string, mode os.FileMode) string {
	l.T.Helper()
	p := filepath.Join(l.Dir, name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		l.T.Fatal(err)
	}
	return p
}

func (l *Lab) writeHerdrCLI() {
	l.T.Helper()
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + hosts.SHQuote(l.CLILog) + `
case "$1" in
  --version) echo "herdr 0.8.2"; exit 0 ;;
esac
if [ "$1" = "--session" ]; then S="$2"; shift 2; fi
case "$1 $2" in
  "session list")
    if [ -S ` + hosts.SHQuote(l.SocketPath()) + ` ]; then echo "` + Session + `  running"; fi
    exit 0 ;;
  "pane report-agent") exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(l.Bin, "herdr"), []byte(script), 0o700); err != nil {
		l.T.Fatal(err)
	}
}

func (l *Lab) StartSSHD() {
	l.T.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sshd != nil {
		return
	}
	d := exec.Command("/usr/sbin/sshd", "-D", "-e", "-f", l.sshdCfg)
	d.Stderr = &l.log
	if err := d.Start(); err != nil {
		l.T.Skipf("sshd: %v", err)
	}
	w := make(chan struct{})
	go func() { _ = d.Wait(); close(w) }()
	l.sshd, l.sshdW = d, w
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if exec.Command("ssh", "-F", l.SSHCfg, "-o", "BatchMode=yes", "-o", "ControlMaster=no", "-o", "ControlPath=none", "labhost", "true").Run() == nil {
			return
		}
		if time.Now().After(end) {
			l.T.Skipf("private sshd did not accept a login: %s", l.log.String())
		}
	}
}

func (l *Lab) StopSSHD() {
	l.mu.Lock()
	d, w := l.sshd, l.sshdW
	l.sshd, l.sshdW = nil, nil
	l.mu.Unlock()
	if d == nil {
		return
	}
	for _, pid := range descendants(d.Process.Pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	_ = syscall.Kill(d.Process.Pid, syscall.SIGKILL)
	select {
	case <-w:
	case <-time.After(5 * time.Second):
	}
}

func descendants(root int) []int {
	out, err := exec.Command("ps", "-eo", "pid=,ppid=").Output()
	if err != nil {
		return nil
	}
	kids := map[int][]int{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil {
			kids[ppid] = append(kids[ppid], pid)
		}
	}
	var all []int
	queue := []int{root}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, k := range kids[cur] {
			all = append(all, k)
			queue = append(queue, k)
		}
	}
	return all
}

func (l *Lab) Run(script string, stdin []byte) (string, error) {
	cmd := exec.Command("ssh", "-F", l.SSHCfg, "-o", "BatchMode=yes", "-o", "ControlMaster=no", "-o", "ControlPath=none", "labhost", script)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("lab ssh: %w: %s", err, out)
	}
	return string(out), nil
}

func (l *Lab) CLICalls() []string {
	b, err := os.ReadFile(l.CLILog)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) > 0 {
			out = append(out, string(line))
		}
	}
	return out
}
