package goneburst

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

type ExitProof struct {
	FromStopping bool
	At           string
}

type Swept struct {
	RunID string
	Proof ExitProof
}

type Who struct {
	BotID string
	Name  string
	Host  string
}

type Span struct {
	From string
	To   string
}

type Deps struct {
	Who     func(ctx context.Context, runID string) (Who, bool)
	Spans   func(ctx context.Context, since string) ([]Span, bool)
	Push    func(ctx context.Context, host string, wave []Gone) error
	Now     func() time.Time
	Age     func(at string) time.Duration
	CmpTS   func(a, b string) int
	Spawn   func(name string, fn func(ctx context.Context))
	Sleep   func(ctx context.Context, d time.Duration) bool
	DataDir string
}

type Burst struct {
	Table   *Table
	D       Deps
	pending atomic.Int64
}

func New(d Deps) *Burst { return &Burst{Table: NewTable(), D: d} }

func (b *Burst) key(host string) string { return b.D.DataDir + "\x00" + host }

func (b *Burst) AfterExit(runID, reason string, proof *ExitProof) {
	if proof == nil || proof.FromStopping || !slices.Contains(CountedReasons, reason) {
		return
	}
	b.noteLater([]Swept{{RunID: runID, Proof: *proof}})
}

func (b *Burst) AfterSweep(swept []Swept) {
	runs := slices.DeleteFunc(slices.Clone(swept), func(s Swept) bool { return s.Proof.FromStopping })
	if len(runs) > 0 {
		b.noteLater(runs)
	}
}

func (b *Burst) noteLater(runs []Swept) {
	if b.pending.Add(1) > MaxPending {
		b.pending.Add(-1)
		slog.Debug("gone burst: too many exits waiting to be recorded; skipped")
		return
	}
	b.D.Spawn("gone burst note", func(ctx context.Context) {
		defer b.pending.Add(-1)
		for _, r := range runs {
			if who, ok := b.D.Who(ctx, r.RunID); ok {
				b.note(ctx, who, r.RunID, r.Proof.At)
			}
		}
	})
}

func (b *Burst) note(ctx context.Context, who Who, runID, at string) {
	now := b.D.Now()
	seen := now.Add(-b.D.Age(at))
	key := b.key(who.Host)
	wave, ev := b.Table.RecordGuarded(key, Gone{BotID: who.BotID, Name: who.Name, RunID: runID, At: at, Seen: seen}, now)
	if wave == nil {
		return
	}
	host := who.Host
	b.D.Spawn("gone burst alert", func(ctx context.Context) { b.alert(ctx, key, host, wave, ev) })
}

func (b *Burst) inSpan(spans []Span, at string) bool {
	return slices.ContainsFunc(spans, func(s Span) bool { return b.D.CmpTS(s.From, at) <= 0 && b.D.CmpTS(at, s.To) < 0 })
}

func (b *Burst) outsideMaintenance(ctx context.Context, key, host string, wave []Gone) []Gone {
	for round := 0; round < MaxRounds; round++ {
		earliest := ""
		for i, g := range wave {
			if i == 0 || g.At < earliest {
				earliest = g.At
			}
		}
		spans, ok := b.D.Spans(ctx, earliest)
		if !ok {
			b.Table.clearQuiet(key)
			slog.Error("could not read the maintenance windows; the gone burst is kept for the next exit to re-evaluate", "host", host, "agents", len(wave))
			return nil
		}
		var kept, dropped []Gone
		for _, g := range wave {
			if !b.inSpan(spans, g.At) {
				kept = append(kept, g)
			} else {
				dropped = append(dropped, g)
			}
		}
		if len(dropped) > 0 {
			b.Table.forget(key, dropped)
		}
		if len(kept) >= Threshold {
			return kept
		}
		if round+1 == MaxRounds {
			break
		}
		if wave = b.Table.requalify(key, b.D.Now()); wave == nil {
			return nil
		}
	}
	if b.Table.deferRecheck(key) {
		b.spawnRecheck(key, host)
	}
	return nil
}

func (b *Burst) spawnRecheck(key, host string) {
	b.D.Spawn("gone burst recheck", func(ctx context.Context) {
		if !b.D.Sleep(ctx, RecheckDelay) {
			return
		}
		if wave, ev := b.Table.takePending(key, b.D.Now()); wave != nil {
			b.alert(ctx, key, host, wave, ev)
		}
	})
}

func (b *Burst) alert(ctx context.Context, key, host string, wave []Gone, ev *Evaluating) {
	defer ev.Release()
	wave = b.outsideMaintenance(ctx, key, host, wave)
	if wave == nil {
		return
	}
	if err := b.D.Push(ctx, host, wave); err != nil {
		b.Table.clearQuiet(key)
		slog.Error("could not queue the agents_gone_burst ops_alert", "host", host, "error", err)
	}
}

func AlertKey(host string, wave []Gone) string {
	first := ""
	if len(wave) > 0 {
		first = wave[0].RunID
	}
	return "ops_alert:daemon:agents_gone_burst:" + host + ":" + first
}

func AlertParts(host string, wave []Gone) (extra map[string]any, detail, action string) {
	names := make([]string, 0, len(wave))
	bots := make([]any, 0, len(wave))
	for _, g := range wave {
		names = append(names, g.Name)
		bots = append(bots, map[string]any{"bot_id": g.BotID, "name": g.Name, "run_id": g.RunID, "gone_at": g.At})
	}
	first, last := "", ""
	if len(wave) > 0 {
		first, last = wave[0].At, wave[len(wave)-1].At
	}
	extra = map[string]any{
		"host": host, "count": len(wave), "bots": bots, "bot_names": names,
		"window_secs": int(Window / time.Second), "first_gone_at": first, "last_gone_at": last,
	}
	detail = fmt.Sprintf("host `%s` 在 %d 秒內有 %d 顆不同的 bot 的 agent 同時不見（%s）。daemon 只把它們的 run 收成 exited，沒有重啟任何一顆。",
		host, int(Window/time.Second), len(wave), strings.Join(names, "、"))
	action = "不是 daemon 的 stop／restart、也不是計畫中的 herdr 維護：查那台 host 上有沒有範圍過大的 pkill／killall／kill -9 -1、OOM 或整台重啟，也可能是使用者一次手動關了多個 pane（daemon.log 搜 `agent gone`／`pane exited`）；autostart 的 bot 照原本規則補開，其餘要人手 `start?resume=native`。"
	return extra, detail, action
}
