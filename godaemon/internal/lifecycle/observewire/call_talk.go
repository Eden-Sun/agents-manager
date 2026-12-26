package observewire

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/calltalk"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
)

const clockSlack = 3 * time.Second

type callTalk struct{ h transcriptHost }

func NewCallTalk(d TranscriptDeps) calltalk.Reader { return callTalk{h: transcriptHost{d: d}} }

func (c callTalk) Read(ctx context.Context, bot db.Bot, run db.Run, cur calltalk.Cursor) (calltalk.Batch, error) {
	if run.NativeSessionID == nil {
		return calltalk.Batch{Next: cur}, nil
	}
	recorded := ""
	if run.TranscriptPath != nil {
		recorded = *run.TranscriptPath
	}
	if key := *run.NativeSessionID + "\n" + recorded; cur.Key != key {
		cur = calltalk.Cursor{Key: key}
	}
	b, r := transcriptBot(bot), transcriptRun(run)
	site, ok, err := c.h.SiteFor(ctx, b, r)
	if err != nil || !ok {
		return calltalk.Batch{Next: cur}, err
	}
	var roots []string
	if cur.Path == "" {
		if roots, err = c.h.ClaudeRoots(ctx, b, r); err != nil {
			return calltalk.Batch{Next: cur}, err
		}
	}
	asked := time.Now()
	got, err := transcript.ClaudeCallTalk(ctx, site, roots, *run.NativeSessionID, recorded, cur.Path, cur.Offset)
	if err != nil {
		return calltalk.Batch{Next: cur}, err
	}
	out := calltalk.Batch{Rows: got.Rows, Next: calltalk.Cursor{Key: cur.Key, Path: got.Path, Offset: got.Offset}}
	if !got.Clock.IsZero() {
		if skew := got.Clock.Sub(asked); skew.Abs() > clockSlack {
			out.Skew = skew
		}
	}
	return out, nil
}
