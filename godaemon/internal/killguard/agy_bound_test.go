//go:build unix

package killguard

import (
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
