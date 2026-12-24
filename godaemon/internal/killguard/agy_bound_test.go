//go:build unix

package killguard

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func guardScript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), RemoteSH)
	if err := os.WriteFile(path, []byte(RemoteScript()), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAnAgyGuardThatCannotFinishInTimeIsCutOffSoTheWrapperAnswersOneDenyBeforeAgysFiveSecondLimit(t *testing.T) {
	want := `{"decision":"deny","reason":"` + UnavailableMsg + `"}`
	for name, leader := range map[string]bool{"hook in its own process group": true, "hook sharing a process group": false} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("/bin/sh", "-c", "'"+guardScript(t)+"' agy || printf '%s\\n' '"+want+"'")
			cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: leader}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			all := make(chan string, 1)
			go func() {
				b, _ := io.ReadAll(stdout)
				all <- string(b)
			}()
			select {
			case got := <-all:
				if got != want+"\n" {
					t.Fatalf("agy must see exactly one deny, got %q", got)
				}
				if took := time.Since(started); took >= 5*time.Second {
					t.Fatalf("the deny took %v; agy cuts the hook off at 5s and then runs the tool", took)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("a guard that never gets its payload did not answer and close its output")
			}
			stdin.Close()
			_ = cmd.Wait()
		})
	}
}

func TestTheAgyGuardDoesNotHoldAnAllowedOrDeniedCommandForTheWatchdog(t *testing.T) {
	script := guardScript(t)
	for payload, deny := range map[string]bool{
		`{"toolCall":{"name":"run_command","args":{"CommandLine":"ls"}}}`:            false,
		`{"toolCall":{"name":"run_command","args":{"CommandLine":"pkill -f node"}}}`: true,
	} {
		cmd := exec.Command("/bin/sh", script, "agy")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
		cmd.Stdin = strings.NewReader(payload)
		started := time.Now()
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(started); took >= 2500*time.Millisecond {
			t.Fatalf("%s: the answer waited %v for the watchdog", payload, took)
		}
		if got := strings.Count(string(out), `"decision":"deny"`); (got == 1) != deny || got > 1 {
			t.Fatalf("%s: %q", payload, out)
		}
	}
}

func TestWrapperFixturesAgreeBetweenGoAndShellGuard(t *testing.T) {
	script := guardScript(t)
	cases := []struct {
		cmd  string
		deny bool
	}{
		{`trap 'kill 0' EXIT`, true},
		{`trap 'pkill -f next' EXIT`, true},
		{`trap "killall node" EXIT`, true},
		{`find . -name x -exec pkill -f node \;`, true},
		{`find . -exec kill -9 -1 \;`, true},
		{`find . -execdir killall node +`, true},
		{`watch -n1 pkill node`, true},
		{`watch 'kill -9 -1'`, true},
		{`watch -n 1 pkill -f claude`, true},
		{`ssh host pkill -f claude`, true},
		{`ssh host 'kill -9 -1'`, true},
		{`ssh -p 2222 host killall node`, true},
		{`find . -exec sh -c 'pkill -f node' \;`, true},
		{`watch -x pkill -f node`, true},
		{`watch -w pkill -f node`, true},
		{`watch -q 5 pkill -f node`, true},
		{`watch -tq 5 pkill -f node`, true},
		{`watch -w -n 2 date`, false},
		{`ssh -S /tmp/sock host pkill -f claude`, true},
		{`ssh -Q cipher host killall node`, true},
		{`ssh -w 127.0.0.1:1080 host killall node`, true},
		{`ssh host 'pkill -f node; echo $(date)'`, true},
		{`trap 'pkill -f node; x=$(date)' EXIT`, true},
		{`watch 'pkill -f node; echo $(date)'`, true},
		{`watch -tn 1 pkill -f node`, true},
		{`ssh -tp 22 host killall node`, true},
		{`ssh host -t killall node`, true},
		{`trap 'kill $!' EXIT`, false},
		{`trap 'kill 4242' EXIT`, false},
		{`trap cleanup EXIT`, false},
		{`trap -p EXIT`, false},
		{`trap "$cmd" EXIT`, false},
		{`trap 'echo "pkill -f node"' EXIT`, false},
		{`trap 'kill $pid' EXIT`, false},
		{`trap 'kill %1' EXIT`, false},
		{`ssh host 'kill $pid'`, false},
		{`find . -exec kill $pid \;`, false},
		{`find . -name '*.sh' -exec grep -l 'x; pkill -f node' {} +`, false},
		{`watch -x grep -l 'x; pkill -f y' .`, false},
		{`find . -name '*.log' -print`, false},
		{`find . -exec rm {} +`, false},
		{`find . -exec kill 4242 \;`, false},
		{`watch -n 1 ls -la`, false},
		{`watch $cmd`, false},
		{`ssh host ls -la`, false},
		{`ssh host kill 4242`, false},
		{`ssh host 'kill $!'`, false},
		{`ssh -p 2222 host 'lsof -ti :3000 | xargs kill'`, false},
		{`ssh host echo pkill -f claude`, false},
		{strings.Repeat(`find . -exec true `, 600) + `-exec true`, false},
	}
	for _, tc := range cases {
		if got := CheckCommand(tc.cmd).Denied; got != tc.deny {
			t.Errorf("go: %q denied=%v want %v", tc.cmd, got, tc.deny)
		}
		raw, err := json.Marshal(map[string]any{"tool_input": map[string]any{"command": tc.cmd}})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", script)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
		cmd.Stdin = strings.NewReader(string(raw))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("awk %q: %v (%s)", tc.cmd, err, out)
		}
		if got := strings.HasPrefix(strings.TrimSpace(string(out)), "{"); got != tc.deny {
			t.Errorf("awk: %q denied=%v want %v (out=%q)", tc.cmd, got, tc.deny, out)
		}
	}
}
