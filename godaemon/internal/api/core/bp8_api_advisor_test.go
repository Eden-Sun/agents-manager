package core

import (
	"net/http"
	"testing"
)

func TestBP8UserRelayCannotConsultAnOrdinaryAPIBot(t *testing.T) {
	e := promptEnv(t)
	for _, mode := range []string{"parent_child", "expert"} {
		t.Run(mode, func(t *testing.T) {
			e.exec(t, "UPDATE projects SET mode=? WHERE id='p'", mode)
			body, h := relayed("pc", asUser, "user-consult", "")
			w := e.do(http.MethodPost, "/api/bots/oa/prompt", body, h)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			got := decode(t, w.Body.String())
			if got["error"] != "member_not_dispatchable" || got["sent"] != false {
				t.Fatalf("body=%v", got)
			}
			e.calls(t, "")
			e.nothingWritten(t)
		})
	}
}
