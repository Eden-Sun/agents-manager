package turnclose

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestAQuotedNotLoggedInSentenceDoesNotMarkButTheWholeLineDoes(t *testing.T) {
	log := portstest.NewCallLog()
	svc := portstest.NewFakeTurnCloseServices(log)
	for _, reply := range []string{
		"我讀到的錯誤是 Not logged in · Please run /login，所以先停下來",
		"Not logged in · Please run /login\n然後呢",
		"Not logged in · Please run /login",
		"好了，測試都過了",
	} {
		if err := LoginAfterReply(ctx, svc, "claude", "b", reply, nil); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, c := range log.Snapshot() {
		got = append(got, c.Method)
	}
	if !slices.Equal(got, []string{"ok", "ok", "auth_failure", "ok"}) {
		t.Fatal(got)
	}
}
