package hook

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
)

var (
	dispatchGuardLimit = 3 * time.Second
	dispatchLimit      = 4 * time.Second
)

func dispatchAgy(argv []string, stdin io.Reader, stdout, stderr io.Writer) {
	if len(argv) == 0 {
		return
	}
	event := argv[0]
	say := func(line string) { _, _ = io.WriteString(stdout, line+"\n") }
	reply := func() {
		if event != "state" && event != "PreToolUse" {
			say("{}")
		}
	}
	fail := func(why string) {
		fmt.Fprintf(stderr, "agents-managerd hook: agy-dispatch %s: %s\n", event, why)
		if event == "PreToolUse" {
			say(agy.UnavailableDecision())
			return
		}
		reply()
	}
	var decoded [2]string
	for i := range decoded {
		if i+1 >= len(argv) {
			break
		}
		b, err := base64.RawURLEncoding.DecodeString(argv[i+1])
		if err != nil {
			fail("bad argument")
			return
		}
		decoded[i] = string(b)
	}
	dataDir, instance := decoded[0], decoded[1]
	bot := os.Getenv("AM_BOT_ID")
	if bot == "" || os.Getenv("AM_HOOK_TOKEN") == "" || os.Getenv("AM_INSTANCE") != instance {
		reply()
		return
	}
	if dataDir == "" {
		fail("no data directory")
		return
	}
	a := Args{Provider: "agy", Bot: bot, Port: defaultPort, DataDir: dataDir, Event: event}
	if p, err := strconv.ParseUint(os.Getenv("AM_PORT"), 10, 16); err == nil {
		a.Port = int(p)
	}
	limit := dispatchLimit
	if event == "PreToolUse" {
		limit = dispatchGuardLimit
	}
	done := make(chan *bytes.Buffer, 1)
	go func() {
		out := &bytes.Buffer{}
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(stderr, "agents-managerd hook: panic: %v\n", r)
				out = nil
			}
			done <- out
		}()
		inner(a, stdin, out, stderr)
	}()
	select {
	case out := <-done:
		switch {
		case out == nil:
			fail("the hook failed")
		case event != "Stop" && event != "state" && strings.HasPrefix(out.String(), "{"):
			_, _ = stdout.Write(out.Bytes())
		default:
			reply()
		}
	case <-time.After(limit):
		fail("no answer in time")
	}
}
