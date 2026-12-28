//go:build unix

package voicecall

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const fakeHelperEnv = "AGM_FAKE_MAC_HELPER"

func init() {
	if home := os.Getenv(fakeHelperEnv); home != "" {
		os.Exit(fakeHelper(home, os.Args[1:]))
	}
}

type fakePlan struct {
	V       int               `json:"v"`
	Check   map[string]string `json:"check"`
	Ready   map[string]string `json:"ready"`
	Fail    string            `json:"fail"`
	Bye     string            `json:"bye"`
	Garbage string            `json:"garbage"`
	Mute    bool              `json:"mute"`
	Slow    int               `json:"slow"`
	Opening int               `json:"opening"`
	Restore int               `json:"restore"`
	Refuse  bool              `json:"refuse"`
	Input   string            `json:"input"`
}

func fakeHelper(home string, args []string) int {
	plan := fakePlan{V: 1}
	if raw, err := os.ReadFile(filepath.Join(home, "plan.json")); err == nil {
		_ = json.Unmarshal(raw, &plan)
	}
	note := func(format string, a ...any) {
		f, err := os.OpenFile(filepath.Join(home, "helper.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, format+"\n", a...)
			_ = f.Close()
		}
	}
	switch args[0] {
	case "check":
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"v": plan.V, "build": "fake", "macos": "15.0", "checks": plan.Check})
		return 0
	case "restore":
		note("restore")
		return plan.Restore
	}
	if len(args) != 3 || args[0] != "serve" || args[1] != "--dir" {
		return 2
	}
	time.Sleep(time.Duration(plan.Slow) * time.Millisecond)
	return fakeServe(home, args[2], plan, note)
}

func fakeServe(home, dir string, plan fakePlan, note func(string, ...any)) int {
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		note("bad dir")
		return 2
	}
	tokenFile := filepath.Join(dir, "token")
	if fi, err := os.Stat(tokenFile); err != nil || fi.Mode().Perm() != 0o600 {
		note("bad token file")
		return 2
	}
	token, err := os.ReadFile(tokenFile)
	_ = os.Remove(tokenFile)
	if secret, derr := hex.DecodeString(string(token)); err != nil || derr != nil || len(secret) != 32 {
		note("bad token")
		return 2
	}
	sock := filepath.Join(dir, "a.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		note("listen %v", err)
		return 2
	}
	conn, err := l.Accept()
	_ = l.Close()
	if err != nil {
		return 1
	}
	defer func() { _ = conn.Close() }()
	var out uint32
	send := func(kind byte, body []byte) {
		head := make([]byte, 8)
		head[0] = kind
		binary.BigEndian.PutUint16(head[2:], uint16(len(body)))
		binary.BigEndian.PutUint32(head[4:], out)
		out++
		_, _ = conn.Write(append(head, body...))
	}
	say := func(m map[string]any) { raw, _ := json.Marshal(m); send(2, raw) }
	var in uint32
	next := func(wait time.Duration) (byte, []byte, error) {
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		head := make([]byte, 8)
		if _, err := io.ReadFull(conn, head); err != nil {
			return 0, nil, err
		}
		if seq := binary.BigEndian.Uint32(head[4:]); seq != in {
			note("bad sequence %d", seq)
		}
		in++
		body := make([]byte, binary.BigEndian.Uint16(head[2:]))
		_, err := io.ReadFull(conn, body)
		if head[0] == 1 && len(body) != 960 || head[1] != 0 {
			note("bad frame")
		}
		return head[0], body, err
	}
	control := func(want string) map[string]any {
		kind, body, err := next(5 * time.Second)
		var m map[string]any
		if err != nil || kind != 2 || json.Unmarshal(body, &m) != nil || m["type"] != want {
			note("expected %s", want)
			return nil
		}
		return m
	}
	hello := control("hello")
	if hello == nil || hello["token"] != string(token) || hello["v"] != float64(1) || plan.Refuse {
		note("hello refused")
		return 1
	}
	note("claude %v", hello["claude_pid"])
	say(map[string]any{"type": "ready", "v": plan.V, "build": "fake", "macos": "15.0", "checks": plan.Ready})
	open := control("open")
	if open == nil {
		return 1
	}
	note("open %v %v", open["pane"], open["herdr_socket"])
	time.Sleep(time.Duration(plan.Opening) * time.Millisecond)
	if plan.Fail != "" {
		say(map[string]any{"type": "failed", "code": plan.Fail})
		return 1
	}
	say(map[string]any{"type": "opened"})
	if plan.Garbage != "" {
		_, _ = conn.Write([]byte(plan.Garbage))
	}
	recording := func() bool { _, err := os.Stat(filepath.Join(home, "recording")); return err == nil }
	frames := make(chan []byte, 256)
	stop, gone := make(chan struct{}), make(chan struct{})
	go func() {
		for {
			kind, body, err := next(10 * time.Second)
			switch {
			case err != nil:
				close(gone)
				return
			case kind == 1:
				select {
				case frames <- body:
				default:
				}
			case strings.Contains(string(body), `"stop"`):
				close(stop)
			}
		}
	}()
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	was, stopped, since, ticks := false, false, time.Time{}, 0
	for {
		select {
		case <-gone:
			note("lost")
			return 0
		case <-stop:
			stop, stopped, since = nil, true, time.Now()
			note("stop")
		case <-t.C:
		}
		ticks++
		if now := recording(); now != was {
			was = now
			say(map[string]any{"type": "state", "claude_recording": now, "input_guard": "held", "stuck_recording": false})
		}
		if plan.Bye != "" && was && ticks > 10 {
			say(map[string]any{"type": "bye", "reason": plan.Bye, "input_restored": false})
			note("bye %s", plan.Bye)
			return 0
		}
		if stopped && !was {
			say(map[string]any{"type": "bye", "reason": "stopped", "input_restored": plan.Input != InputNone, "input": plan.Input})
			note("bye stopped")
			return 0
		}
		if stopped && time.Since(since) > 200*time.Millisecond {
			say(map[string]any{"type": "state", "claude_recording": true, "input_guard": "held", "stuck_recording": true})
			since = time.Now()
		}
		if plan.Mute {
			continue
		}
		select {
		case f := <-frames:
			f[0] ^= 0xff
			send(1, f)
		default:
			send(1, make([]byte, 960))
		}
	}
}
