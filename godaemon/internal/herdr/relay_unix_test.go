//go:build unix

package herdr

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(stat)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && i+2 < len(s) && s[i+2] == 'Z'
}

func waitGone(t *testing.T, what string, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("%s (pid %d) is still alive 5s after the exchange returned", what, pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sshLikeRelay(sock, pidFile string) *Relay {
	return NewRelay([]string{"sh", "-c", `exec 3<&0; python3 -u -c "$0" "$1" <&3 3<&- & exec 3<&-; echo $$ $! > "$2.tmp" && mv "$2.tmp" "$2"; wait`, RemotePy, sock, pidFile})
}

func TestACutShortExchangeLeavesNeitherTheLocalNorTheRemoteRelayBehind(t *testing.T) {
	type cut struct {
		name string
		call func(c *Client, asked <-chan struct{}) error
	}
	for _, k := range []cut{
		{"canceled", func(c *Client, asked <-chan struct{}) error {
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				<-asked
				cancel()
			}()
			_, err := c.PingContext(ctx)
			return err
		}},
		{"deadline", func(c *Client, asked <-chan struct{}) error {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, err := c.PingContext(ctx)
			return err
		}},
		{"relay-timeout", func(c *Client, asked <-chan struct{}) error {
			_, err := c.CallTimeout("pane.read", map[string]any{}, 300*time.Millisecond)
			return err
		}},
	} {
		t.Run(k.name, func(t *testing.T) {
			asked := make(chan struct{}, 1)
			hold := make(chan struct{})
			defer close(hold)
			var reached atomic.Bool
			sock := fakeServer(t, func(conn net.Conn, _ fakeReq) {
				reached.Store(true)
				asked <- struct{}{}
				<-hold
			})
			pidFile := filepath.Join(t.TempDir(), "remote.pid")
			relay := sshLikeRelay(sock, pidFile)
			client := NewClient("/nonexistent/herdr.sock")
			client.SetRelay(relay)
			defer client.relayClose()
			if err := k.call(client, asked); err == nil {
				t.Fatal("a cut-short exchange reports an error")
			}
			if !reached.Load() {
				t.Fatal("the request must have reached the herdr socket before the cut")
			}
			raw, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pids := strings.Fields(string(raw))
			if len(pids) != 2 {
				t.Fatalf("pid file %q", raw)
			}
			local, err1 := strconv.Atoi(pids[0])
			remote, err2 := strconv.Atoi(pids[1])
			if err1 != nil || err2 != nil {
				t.Fatalf("pid file %q", raw)
			}
			waitGone(t, "the local relay process", local)
			waitGone(t, "the remote relay", remote)
		})
	}
}

func relayPID(t *testing.T, r *Relay) int {
	t.Helper()
	r.busy <- struct{}{}
	defer func() { <-r.busy }()
	if r.proc == nil || r.proc.cmd.Process == nil {
		t.Fatal("the relay has no running process")
	}
	return r.proc.cmd.Process.Pid
}

func TestReplacingOrClearingTheRelayStopsTheOldRelayProcess(t *testing.T) {
	for _, next := range []string{"cleared", "replaced"} {
		t.Run(next, func(t *testing.T) {
			sock := echoServer(t)
			client := NewClient("/nonexistent/herdr.sock")
			old := localRelay(sock)
			client.SetRelay(old)
			if _, err := client.Call("pane.read", map[string]any{}); err != nil {
				t.Fatalf("call through the relay: %v", err)
			}
			pid := relayPID(t, old)
			var fresh *Relay
			if next == "replaced" {
				fresh = localRelay(sock)
			}
			client.SetRelay(fresh)
			defer client.relayClose()
			waitGone(t, "the old relay process", pid)
			got := old.Exchange(context.Background(), reqLine("late", "pane.read"), "late", time.Second)
			if got.Sent {
				t.Fatal("a relay taken off the client must not start a new process")
			}
			old.busy <- struct{}{}
			left := old.proc
			<-old.busy
			if left != nil {
				t.Fatal("a relay taken off the client must not keep a process")
			}
		})
	}
}
