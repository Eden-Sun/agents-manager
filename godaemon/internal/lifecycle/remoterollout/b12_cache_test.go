package remoterollout

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
)

func TestCodexPendingDoesNotReuseAnotherHostsQuestionAtTheSameGeneration(t *testing.T) {
	p := pendingSetup(t)
	p.want(t, "Remote question?=A/B", true, 1)
	const host = "other-host"
	p.sqlNow("UPDATE projects SET host='other-host' WHERE id='p'")(t.Context())
	p.ids[host+"/cx-test"] = map[string]string{"CODEX_HOME": "$HOME/.codex-other"}
	p.exec.out = strings.Replace(askLine, "Remote question?", "Other question?", 1)
	questions, ok := p.r.RemotePending(t.Context(), p.bot(), p.run(), host, "abc")
	if !ok || titles(questions) != "Other question?=A/B" ||
		!slices.Equal(p.exec.cmds, []string{Script("$HOME/.codex-remote", "abc"), Script("$HOME/.codex-other", "abc")}) {
		t.Fatalf("questions=%q ok=%v calls=%d", titles(questions), ok, p.reads())
	}
}

type simulatedPendingDeadline struct {
	context.Context
	done chan struct{}
}

func (d simulatedPendingDeadline) Done() <-chan struct{} { return d.done }

func (d simulatedPendingDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestCodexPendingFreshnessStartsWhenTheReadReturnsOrTimesOut(t *testing.T) {
	for _, name := range []string{"completed", "timeout"} {
		t.Run(name, func(t *testing.T) {
			p := pendingSetup(t)
			s := &pendingSlot{lock: make(chan struct{}, 1)}
			ctx := simulatedPendingDeadline{t.Context(), make(chan struct{})}
			read := func(context.Context) ([]codexasync.AsyncQuestion, bool) {
				p.clock.add(7 * time.Second)
				if name == "timeout" {
					close(ctx.done)
					return nil, false
				}
				return []codexasync.AsyncQuestion{{Title: "first"}}, true
			}
			if _, ok := p.r.readThrough(ctx, s, read); ok != (name == "completed") {
				t.Fatalf("read ok=%v", ok)
			}
			p.clock.add(FreshFor - time.Nanosecond)
			calls := 0
			refresh := func(context.Context) ([]codexasync.AsyncQuestion, bool) {
				calls++
				return []codexasync.AsyncQuestion{{Title: "refreshed"}}, true
			}
			if _, ok := p.r.readThrough(t.Context(), s, refresh); ok != (name == "completed") || calls != 0 {
				t.Fatalf("fresh slot lost before the read's end plus TTL: ok=%v calls=%d", ok, calls)
			}
			p.clock.add(time.Nanosecond)
			if q, ok := p.r.readThrough(t.Context(), s, refresh); !ok || titles(q) != "refreshed=" || calls != 1 {
				t.Fatalf("stale slot was not refreshed: questions=%q ok=%v calls=%d", titles(q), ok, calls)
			}
		})
	}
}
