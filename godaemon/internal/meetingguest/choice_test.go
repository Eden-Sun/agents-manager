//go:build unix

package meetingguest

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const noModelAnswer = `{"type":"system","subtype":"init","tools":[],"mcp_servers":[],"permissionMode":"dontAsk","claude_code_version":"2.1.358"}
{"type":"assistant","message":{"content":[]},"error":"model_not_found"}
{"type":"result","subtype":"success","is_error":true,"result":"There's an issue with the selected model."}
`

func TestALoginWithoutTheBestModelGetsTheNextOne(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	h.put("no-"+DefaultModel, noModelAnswer)
	for range 2 {
		g, err := s.Start(context.Background(), Params{Host: "mac", Name: "弱雞", Briefing: "x"})
		if err != nil {
			t.Fatal(err)
		}
		got := args(h.get("guest.args"))
		if got[0] != "--model" || got[1] != FallbackModel || slices.Contains(got, "--effort") {
			t.Errorf("flags %q", got[:4])
		}
		if !strings.Contains(h.get("guest.in"), `you are called "弱雞"`) {
			t.Error("the guest does not know its name")
		}
		g.Close()
	}
	if n := strings.Count(h.get("oneoff.runs"), "run"); n != 2 {
		t.Errorf("%d checks for one login", n)
	}
	h.put("no-"+FallbackModel, noModelAnswer)
	if _, err := newService(t, h).Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != CodeStart {
		t.Error(err)
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}
