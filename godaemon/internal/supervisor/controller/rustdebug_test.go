package controller

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLcDebugMatchesRustDebugFormatting(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&ports.LcError{Kind: ports.LcUpstream, Message: `herdr "x" down` + "\n"}, `Upstream("herdr \"x\" down\n")`},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, `NotFound("bot")`},
		{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"retryable": true, "sent": false, "retry_after_secs": float64(10), "reason": "maintenance_state_unavailable"}},
			`Unavailable(Object {"reason": String("maintenance_state_unavailable"), "retry_after_secs": Number(10), "retryable": Bool(true), "sent": Bool(false)})`},
		{&ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"a": []any{nil, 1.5}}}, `Forbidden(Object {"a": Array [Null, Number(1.5)]})`},
		{&ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{}}, `NotFoundValue(Object {})`},
		{errors.New("raw"), `Upstream("raw")`},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "zero\u200bwidth"}, `Upstream("zero\u{200b}width")`},
	}
	for _, c := range cases {
		if got := lcDebug(c.err); got != c.want {
			t.Errorf("lcDebug(%v)\n got %s\nwant %s", c.err, got, c.want)
		}
	}
}

func TestAnUpstreamDispatchFailureRecordsTheRustDebugText(t *testing.T) {
	e := newEnv(t, "")
	e.turns.reply = func(promptCall) (ports.PromptOut, error) {
		return ports.PromptOut{}, &ports.LcError{Kind: ports.LcUpstream, Message: "herdr socket closed"}
	}
	a := e.assign("up-1", "w1", "做 X")
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Error == nil || *r.Error != `Upstream("herdr socket closed")` {
		t.Fatalf("%+v %v", r, r.Error)
	}
}
