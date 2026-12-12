package changelogtext

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

func TestAPaidReplyIsSavedAndNotResentWhenShutdownCancelsRightAfterIt(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.svc.API.Spend = &claudeapi.SpendLog{Files: localfs.New(), Clock: b.svc.Clock, Path: claudeapi.SpendPath(b.dir)}
		b.script(func(_ context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
			b.stop()
			return translated(r), goodUsage(), nil
		})
		fp := b.post(whole).Fingerprint
		synctest.Wait()
		since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
		if got := claudeapi.ReadSpendSince(context.Background(), localfs.New(), b.dir, since); len(got) != 1 {
			t.Fatal("付費返回後取消，帳沒落下", got)
		}
		b.restart()
		if a := b.onDisk(fp).last(); a == nil || a.State != stateCompleted {
			t.Fatalf("after restart: %+v", a)
		}
		b.get(whole)
		b.wantSent(1, "restart after a paid reply")
	})
}
