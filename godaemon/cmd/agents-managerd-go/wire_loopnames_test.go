package main

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

func TestTheLoopNamesThePackagesExportPassTheStartupSchedule(t *testing.T) {
	c := shadowCore(t, nil)
	c.loops = nil
	for _, name := range []string{
		webpush.ClaudeAliasLoopName, webpush.IncidentLoopName, webpush.MainLoopName, webpush.NewModelsLoopName, webpush.ResetCreditLoopName,
		quota.AgyLoginWatcherLoopName, quota.AgyIdentityPollerLoopName, quota.AgyKickstartLoopName,
		memproc.MemstatLoopName,
	} {
		c.loops = append(c.loops, loop{name: name, restartable: true, run: func(context.Context) {}})
	}
	if problems := c.validateSchedule(); len(problems) != 0 {
		t.Fatalf("a loop registered under its package's name must start: %q", problems)
	}
	c.loops = []loop{{name: "webpush-extra", restartable: true, run: func(context.Context) {}}}
	want := []string{"背景迴圈 webpush-extra 沒登記在 knownLoops"}
	if problems := c.validateSchedule(); !reflect.DeepEqual(problems, want) {
		t.Fatalf("the two webpush loops no longer share one name: %q", problems)
	}
}
