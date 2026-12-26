//go:build unix

package killguard

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const guardDeadline = 60 * time.Second

func guardShells(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{"sh": {"/bin/sh"}}
	for name, args := range map[string][]string{"dash": nil, "bash": {"--posix"}, "busybox": {"sh"}} {
		if p, err := exec.LookPath(name); err == nil {
			out[name] = append([]string{p}, args...)
		} else {
			t.Logf("%s is not installed", name)
		}
	}
	return out
}

func guardWith(t *testing.T, awk string) string {
	t.Helper()
	const call = "LC_ALL=C awk "
	script := RemoteScript()
	if strings.Count(script, call) != 1 {
		t.Fatalf("the script must start awk once with %q", call)
	}
	path := filepath.Join(t.TempDir(), RemoteSH)
	if err := os.WriteFile(path, []byte(strings.Replace(script, call, "LC_ALL=C '"+awk+"' ", 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func guardWithoutCPULimit(t *testing.T, awk string) string {
	t.Helper()
	const limit = "ulimit -t 10 2>/dev/null\n"
	path := guardWith(t, awk)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), limit) != 1 {
		t.Fatalf("the script must set %q once", limit)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), limit, "", 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func toolDir(t *testing.T, awk string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "awk"), []byte(awk), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func waitFile(t *testing.T, path string) string {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b))
		}
	}
	t.Fatalf("%s was not written", path)
	return ""
}

func waitGuard(t *testing.T, cmd *exec.Cmd, began time.Time) *os.ProcessState {
	t.Helper()
	type res struct {
		st  *os.ProcessState
		err error
	}
	ch := make(chan res, 1)
	go func() {
		st, err := cmd.Process.Wait()
		ch <- res{st, err}
	}()
	d := guardDeadline - time.Since(began)
	if d < time.Second {
		d = time.Second
	}
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.st
	case <-time.After(d):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatalf("guard did not exit within %v; killed its process group", guardDeadline)
		return nil
	}
}

func guardWithIntRace(t *testing.T, awk string) string {
	t.Helper()
	const anchor = "AM_AWK=$!\n"
	path := guardWithoutCPULimit(t, awk)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), anchor) != 1 {
		t.Fatalf("the script must assign AM_AWK once with %q", anchor)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), anchor, "sleep 1\n"+anchor, 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func stillRuns(pid string) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", pid).Output()
	stat := strings.TrimSpace(string(out))
	return stat != "" && !strings.HasPrefix(stat, "Z")
}

func outlives(pid string) bool {
	for end := time.Now().Add(10 * time.Second); stillRuns(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			return true
		}
	}
	return false
}

func killLeftover(t *testing.T, pid string) {
	t.Helper()
	if stillRuns(pid) {
		_ = exec.Command("kill", "-9", pid).Run()
	}
}

func TestAHungAwkDoesNotOutliveTheGuard(t *testing.T) {
	ints := make(chan os.Signal, 1)
	signal.Notify(ints, syscall.SIGINT)
	t.Cleanup(func() { signal.Stop(ints) })
	for shell, argv := range guardShells(t) {
		for _, tc := range []struct {
			name, provider string
			sig            syscall.Signal
		}{
			{"the agy watchdog", "agy", 0},
			{"TERM to the shell only", "claude", syscall.SIGTERM},
			{"INT to the process group", "grok", syscall.SIGINT},
			{"HUP to the shell only", "codex", syscall.SIGHUP},
			{"KILL to the shell only", "claude", syscall.SIGKILL},
			{"TERM to the agy shell only", "agy", syscall.SIGTERM},
		} {
			t.Run(shell+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				dir := toolDir(t, "#!/bin/sh\necho $$ > \"${0%/*}/pid\"\nwhile :; do :; done\n")
				cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], guardWithoutCPULimit(t, filepath.Join(dir, "awk")), tc.provider)...)
				cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
				cmd.Stdin = strings.NewReader(`{"tool_input":{"command":"ls"}}`)
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				stderr, err := cmd.StderrPipe()
				if err != nil {
					t.Fatal(err)
				}
				var stdout bytes.Buffer
				cmd.Stdout = &stdout
				started := time.Now()
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				closed := make(chan struct{})
				go func() {
					_, _ = io.Copy(io.Discard, stderr)
					close(closed)
				}()
				pid := waitFile(t, filepath.Join(dir, "pid"))
				defer killLeftover(t, pid)
				began := time.Now()
				if tc.sig != 0 {
					target := cmd.Process.Pid
					if tc.sig == syscall.SIGINT {
						target = -target
					}
					if err := syscall.Kill(target, tc.sig); err != nil {
						t.Fatal(err)
					}
				}
				state := waitGuard(t, cmd, began)
				want := tc.sig
				if want == 0 {
					want = syscall.SIGKILL
				}
				ws := state.Sys().(syscall.WaitStatus)
				watchdogWon := tc.provider == "agy" && ws.Signal() == syscall.SIGKILL && time.Since(started) >= 3*time.Second
				if !ws.Signaled() || ws.Signal() != want && !watchdogWon {
					t.Errorf("the guard ended with %v, want signal %v", state, want)
				}
				select {
				case <-closed:
				case <-time.After(guardDeadline - time.Since(began)):
					t.Errorf("a child still held the guard's stderr after %v", time.Since(began))
				}
				if outlives(pid) {
					t.Errorf("awk %s still runs %v later", pid, time.Since(began))
				}
				_ = cmd.Wait()
				if stdout.Len() != 0 {
					t.Errorf("a guard that was cut off must leave the answer to its caller, got %q", stdout.String())
				}
			})
		}
	}
}

func TestTheAwkChildRunsUnderACPULimit(t *testing.T) {
	for shell, argv := range guardShells(t) {
		dir := toolDir(t, "#!/bin/sh\nulimit -t > \"${0%/*}/limit\"\necho ALLOW\n")
		cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], guardWith(t, filepath.Join(dir, "awk")), "claude")...)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(`{}`)
		if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("%s: %q %v", shell, out, err)
		}
		if got := waitFile(t, filepath.Join(dir, "limit")); got != "10" {
			t.Errorf("%s: awk ran with a CPU limit of %q seconds", shell, got)
		}
	}
}

func TestEveryProviderKeepsItsAnswerAcrossShellsAndAwks(t *testing.T) {
	hookDeny := func(msg string) string {
		return `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"` + msg + `"}}` + "\n"
	}
	agyDeny := func(msg string) string { return `{"decision":"deny","reason":"` + msg + `"}` + "\n" }
	awks := map[string]string{}
	for name, args := range map[string]string{"awk": "", "gawk": "", "mawk": "", "original-awk": "", "busybox": " awk"} {
		if p, err := exec.LookPath(name); err == nil {
			awks[name] = "#!/bin/sh\nexec '" + p + "'" + args + " \"$@\"\n"
		}
	}
	broken := map[string]string{"fails": "#!/bin/sh\nexit 3\n", "fails after an answer": "#!/bin/sh\necho ALLOW\nexit 3\n", "says nothing": "#!/bin/sh\nexit 0\n", "is killed": "#!/bin/sh\nkill -9 $$\n"}
	for shell, argv := range guardShells(t) {
		run := func(awk, provider, command string) (string, string, int) {
			cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], guardWith(t, filepath.Join(toolDir(t, awk), "awk")), provider)...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
			cmd.Stdin = strings.NewReader(`{"tool_input":{"command":"` + command + `"}}`)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
				t.Fatal(err)
			}
			return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
		}
		for _, provider := range []string{"claude", "codex", "grok", "agy"} {
			deny := hookDeny
			if provider == "agy" {
				deny = agyDeny
			}
			for name, awk := range awks {
				if out, errs, rc := run(awk, provider, "ls"); out != "" || errs != "" || rc != 0 {
					t.Errorf("%s/%s/%s allow: %q %q %d", shell, name, provider, out, errs, rc)
				}
				if out, errs, rc := run(awk, provider, "pkill -f node"); out != deny(PKILLDeny) || errs != "" || rc != 0 {
					t.Errorf("%s/%s/%s deny: %q %q %d", shell, name, provider, out, errs, rc)
				}
			}
			wantOut, wantRC := "", 2
			if provider == "grok" || provider == "agy" {
				wantOut, wantRC = deny(UnavailableMsg), 0
			}
			for name, awk := range broken {
				if out, errs, rc := run(awk, provider, "ls"); out != wantOut || !strings.Contains(errs, UnavailableMsg+"\n") || rc != wantRC {
					t.Errorf("%s/awk %s/%s: %q %q %d", shell, name, provider, out, errs, rc)
				}
			}
		}
	}
}

func TestAMissingSleepOnlyMattersToAgy(t *testing.T) {
	for shell, argv := range guardShells(t) {
		if shell == "busybox" {
			continue
		}
		dir := toolDir(t, "#!/bin/sh\n/bin/sleep 0.3\necho ALLOW\n")
		for _, tool := range []string{"head", "cat"} {
			p, err := exec.LookPath(tool)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(p, filepath.Join(dir, tool)); err != nil {
				t.Fatal(err)
			}
		}
		for _, provider := range []string{"claude", "codex", "grok", "agy"} {
			cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], guardWith(t, filepath.Join(dir, "awk")), provider)...)
			cmd.Env = []string{"PATH=" + dir, "AM_BOT_ID=b"}
			cmd.Stdin = strings.NewReader(`{}`)
			if out, err := cmd.Output(); (err == nil) != (provider != "agy") || len(out) != 0 {
				t.Errorf("%s/%s: %q %v", shell, provider, out, err)
			}
		}
	}
}

func TestAHungAwkDoesNotOutliveTheHookWrapper(t *testing.T) {
	for shell, argv := range guardShells(t) {
		for _, provider := range []string{"claude", "agy"} {
			for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
				t.Run(shell+"/"+provider+"/"+sig.String(), func(t *testing.T) {
					t.Parallel()
					dir := toolDir(t, "#!/bin/sh\necho $$ > \"${0%/*}/pid\"\nwhile :; do :; done\n")
					guard := strings.Join(append(argv[:len(argv):len(argv)], guardWithoutCPULimit(t, filepath.Join(dir, "awk")), provider), " ")
					cmd := exec.Command("/bin/sh", "-c", guard+" || { echo unavailable >&2; exit 2; }")
					cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
					cmd.Stdin = strings.NewReader(`{"tool_input":{"command":"ls"}}`)
					stderr, err := cmd.StderrPipe()
					if err != nil {
						t.Fatal(err)
					}
					if err := cmd.Start(); err != nil {
						t.Fatal(err)
					}
					closed := make(chan struct{})
					go func() {
						_, _ = io.Copy(io.Discard, stderr)
						close(closed)
					}()
					pid := waitFile(t, filepath.Join(dir, "pid"))
					defer killLeftover(t, pid)
					if err := cmd.Process.Signal(sig); err != nil {
						t.Fatal(err)
					}
					if _, err := cmd.Process.Wait(); err != nil {
						t.Fatal(err)
					}
					select {
					case <-closed:
					case <-time.After(guardDeadline):
						t.Error("a child still held the hook's stderr")
					}
					if outlives(pid) {
						t.Errorf("awk %s still runs", pid)
					}
				})
			}
		}
	}
}

func TestAIntDuringAwkStartupStillKillsAwk(t *testing.T) {
	ints := make(chan os.Signal, 1)
	signal.Notify(ints, syscall.SIGINT)
	t.Cleanup(func() { signal.Stop(ints) })
	for shell, argv := range guardShells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			dir := toolDir(t, "#!/bin/sh\necho $$ > \"${0%/*}/pid\"\nwhile :; do :; done\n")
			cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], guardWithIntRace(t, filepath.Join(dir, "awk")), "grok")...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "AM_BOT_ID=b"}
			cmd.Stdin = strings.NewReader(`{"tool_input":{"command":"ls"}}`)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			closed := make(chan struct{})
			go func() {
				_, _ = io.Copy(io.Discard, stderr)
				close(closed)
			}()
			pid := waitFile(t, filepath.Join(dir, "pid"))
			defer killLeftover(t, pid)
			began := time.Now()
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
			state := waitGuard(t, cmd, began)
			ws := state.Sys().(syscall.WaitStatus)
			if !ws.Signaled() || ws.Signal() != syscall.SIGINT {
				t.Errorf("the guard ended with %v, want signal INT", state)
			}
			select {
			case <-closed:
			case <-time.After(guardDeadline - time.Since(began)):
				t.Errorf("a child still held the guard's stderr after %v", time.Since(began))
			}
			if outlives(pid) {
				t.Errorf("awk %s still runs %v later", pid, time.Since(began))
			}
			_ = cmd.Wait()
			if stdout.Len() != 0 {
				t.Errorf("a guard that was cut off must leave the answer to its caller, got %q", stdout.String())
			}
		})
	}
}
