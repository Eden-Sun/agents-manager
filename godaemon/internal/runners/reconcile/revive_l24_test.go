package reconcile

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func l24StarterCalls(re *runnerEnv, bot string) int {
	re.starter.mu.Lock()
	defer re.starter.mu.Unlock()
	n := 0
	for _, id := range re.starter.calls {
		if id == bot {
			n++
		}
	}
	return n
}

func TestL24AutostartRetriesWhileIdentityDetectionIsNotReady(t *testing.T) {
	re := newRunnerEnv(t)
	bot := re.autostartBot("ident-wait", "claude")
	re.exec("UPDATE bots SET identity='cc9' WHERE id=?", bot)
	re.starter.fail[bot] = []error{&ports.LcError{Kind: ports.LcUpstream, Message: "主機 local 工具與身份尚在偵測中，暫時無法驗證身份 `cc9`；請稍後重試"}}
	if !re.r.AutostartAfterReconcile(context.Background(), "local", true) {
		t.Fatal("ran")
	}
	eventually(t, "偵測完成後重試補起", func() bool { return re.activeRunID(bot) != "" })
	eventually(t, "the pass completes after the retry", func() bool { return re.r.AutostartStatus("local") == AutostartDone })
	if got := l24StarterCalls(re, bot); got != 2 {
		t.Fatalf("starter calls=%d, want the upstream failure plus one retry", got)
	}
}

func TestL24AutostartDoesNotRetryWhenIdentityIsKnownMissing(t *testing.T) {
	re := newRunnerEnv(t)
	bot := re.autostartBot("ident-gone", "claude")
	re.exec("UPDATE bots SET identity='cc9' WHERE id=?", bot)
	re.starter.fail[bot] = []error{&ports.LcError{
		Kind: ports.LcConflict,
		Body: map[string]any{"error": "conflict", "reason": "identity is not known on this host", "identity": "cc9", "host": "local"},
	}}
	if !re.r.AutostartAfterReconcile(context.Background(), "local", true) {
		t.Fatal("ran")
	}
	eventually(t, "the pass completes without starting it", func() bool { return re.r.AutostartStatus("local") == AutostartDone })
	if re.activeRunID(bot) != "" {
		t.Fatal("a known-missing identity must refuse the start")
	}
	if got := l24StarterCalls(re, bot); got != 1 {
		t.Fatalf("starter calls=%d, want exactly one refused attempt and no retry", got)
	}
}
