package updatewatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	Sweep           = 30 * time.Second
	DiskVersionTTL  = 300 * time.Second
	RetiredKeepSecs = 30 * 60
)

const (
	sqlLiveBotIDs = `SELECT id FROM bots
          WHERE deleted_at IS NULL
             OR deleted_at >= ?
             OR EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = bots.id AND r.state IN ('starting','running','stopping'))`
	sqlSetNotice      = "UPDATE runs SET update_notice = ? WHERE id = ? AND update_notice IS ?"
	sqlTriageVersions = "SELECT version FROM release_triage WHERE kind = ?"
	sqlBotKind        = "SELECT kind FROM bots WHERE id = ?"
)

func versionString(s string) (string, bool) {
	parts, ok := rstime.ParseVersion(s)
	if !ok {
		return "", false
	}
	out := make([]string, len(parts))
	for i, n := range parts {
		out[i] = fmt.Sprint(n)
	}
	return strings.Join(out, "."), true
}

func cmpVersion(a, b string) (int, bool) {
	av, aok := rstime.ParseVersion(a)
	bv, bok := rstime.ParseVersion(b)
	if !aok || !bok {
		return 0, false
	}
	return slices.Compare(av, bv), true
}

func RunningVersion(statusJSON *string) (string, bool) {
	if statusJSON == nil {
		return "", false
	}
	var doc map[string]any
	if json.Unmarshal([]byte(*statusJSON), &doc) != nil {
		return "", false
	}
	v, ok := doc["version"].(string)
	if !ok {
		return "", false
	}
	return versionString(v)
}

func VersionNotice(disk, running string) (string, bool) {
	c, ok := cmpVersion(disk, running)
	if !ok || c <= 0 {
		return "", false
	}
	return fmt.Sprintf("磁碟上已是 %s（這個 run 跑的是 %s）· 重啟套用", disk, running), true
}

func LiveBotIDs(ctx context.Context, s *db.CoreStore) ([]string, error) {
	var out []string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveBotIDs, db.IsoIn(-RetiredKeepSecs))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

func strp(s string) *string { return &s }

func installedTo(notice, disk *string) bool {
	if notice == nil {
		return false
	}
	installed, ok := upstreamupdate.ClaudeInstalledTo(*notice)
	if !ok {
		return false
	}
	if disk == nil {
		return true
	}
	c, ok := cmpVersion(*disk, installed)
	return !ok || c >= 0
}

func ClaudeNotice(screenNotice, disk, running, upstream, existing *string) *string {
	var previousInstalled *string
	if installedTo(existing, disk) {
		previousInstalled = existing
	}
	installed := disk
	if installed == nil {
		installed = running
	}
	keepRestart := disk == nil && existing != nil && strings.Contains(*existing, "重啟套用") && !strings.Contains(*existing, "需安裝")
	var belowUpstream *string
	if upstream != nil && installed != nil {
		if c, ok := cmpVersion(*installed, *upstream); ok && c < 0 {
			belowUpstream = upstream
		}
	}
	versionBased := func() *string {
		if disk != nil && running != nil {
			if n, ok := VersionNotice(*disk, *running); ok {
				return &n
			}
		}
		if screenNotice != nil {
			return screenNotice
		}
		return previousInstalled
	}
	if keepRestart {
		return existing
	}
	if belowUpstream != nil {
		from := disk
		if from == nil {
			from = running
		}
		return strp(upstreamupdate.ClaudePendingText(from, *belowUpstream))
	}
	if upstream == nil && existing != nil {
		if target, ok := upstreamupdate.ClaudePendingTo(*existing); ok {
			stillPending := true
			if disk != nil {
				if c, ok := cmpVersion(*disk, target); ok {
					stillPending = c < 0
				}
			}
			if stillPending {
				return existing
			}
		}
	}
	return versionBased()
}

type diskEntry struct {
	at        time.Time
	authority ports.HostFence
	version   *string
}

type DiskVersions struct {
	Fence     func(ctx context.Context, host string) (ports.HostFence, bool)
	IsCurrent func(ctx context.Context, fence ports.HostFence) bool
	Probe     func(ctx context.Context, host, kind string) (string, error)
	Mono      func() time.Time
	mu        sync.Mutex
	cache     map[string]diskEntry
}

type Observation struct {
	Version *string
	Fence   ports.HostFence
}

func (d *DiskVersions) mono() time.Time {
	if d.Mono != nil {
		return d.Mono()
	}
	return time.Now()
}

func (d *DiskVersions) Get(ctx context.Context, host, kind string) (Observation, bool) {
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return Observation{}, false
	}
	key := kind + "@" + host
	d.mu.Lock()
	entry, hit := d.cache[key]
	fresh := hit && entry.authority.SameAuthority(fence) && d.mono().Sub(entry.at) < DiskVersionTTL
	if fresh {
		d.mu.Unlock()
		if !d.IsCurrent(ctx, fence) {
			return Observation{}, false
		}
		return Observation{Version: entry.version, Fence: fence}, true
	}
	delete(d.cache, key)
	d.mu.Unlock()
	var version *string
	if v, err := d.Probe(ctx, host, kind); err == nil {
		version = &v
	}
	if !d.IsCurrent(ctx, fence) {
		return Observation{}, false
	}
	d.mu.Lock()
	if d.cache == nil {
		d.cache = map[string]diskEntry{}
	}
	d.cache[key] = diskEntry{at: d.mono(), authority: fence, version: version}
	d.mu.Unlock()
	return Observation{Version: version, Fence: fence}, true
}

func (d *DiskVersions) Seed(host, kind string, fence ports.HostFence, version *string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cache == nil {
		d.cache = map[string]diskEntry{}
	}
	d.cache[kind+"@"+host] = diskEntry{at: d.mono(), authority: fence, version: version}
}

func (d *DiskVersions) Forget(host, kind string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.cache, kind+"@"+host)
}

type Deps struct {
	Store        *db.CoreStore
	Disk         *DiskVersions
	ReadPane     func(ctx context.Context, run db.Run, lines int) (string, bool)
	Observe      func(ctx context.Context, run db.Run, kind, screen string)
	RetainRuns   func(ctx context.Context, active []string)
	RetainBots   func(ctx context.Context, live []string)
	BotHost      func(ctx context.Context, botID string) (string, error)
	ClaudeTarget func(host string) (string, bool)
	BotStatus    func(ctx context.Context, botID string)
	RunIfCurrent func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	MuseVersion  func(ctx context.Context, run db.Run) (*string, error)
	MuseJobs     func(ctx context.Context, run db.Run)
}

type Watcher struct {
	d     Deps
	every time.Duration
}

func New(d Deps) (*Watcher, error) {
	if d.Store == nil || d.Disk == nil || d.Disk.Fence == nil || d.Disk.IsCurrent == nil || d.Disk.Probe == nil || d.ReadPane == nil ||
		d.Observe == nil || d.RetainRuns == nil || d.RetainBots == nil || d.BotHost == nil || d.ClaudeTarget == nil || d.BotStatus == nil || d.RunIfCurrent == nil ||
		d.MuseVersion == nil || d.MuseJobs == nil {
		return nil, errors.New("update watch: every dependency is required")
	}
	return &Watcher{d: d, every: Sweep}, nil
}

func (w *Watcher) activeRuns(ctx context.Context) ([]db.Run, error) {
	var runs []db.Run
	err := w.d.Store.Read(func(q db.CoreConn) error {
		var err error
		runs, err = db.AllActiveRuns(ctx, q)
		return err
	})
	return runs, err
}

func (w *Watcher) botKind(ctx context.Context, botID string) (string, bool) {
	var kind string
	found := false
	err := w.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlBotKind, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(db.StrictDests(&kind)...)
		}
		return rows.Err()
	})
	return kind, err == nil && found
}

func (w *Watcher) ledgerMax(ctx context.Context, kind string) *string {
	var best *string
	err := w.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlTriageVersions, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(db.StrictDests(&v)...); err != nil {
				return err
			}
			if _, ok := rstime.ParseVersion(v); !ok {
				continue
			}
			if best == nil {
				best = strp(v)
			} else if c, _ := cmpVersion(v, *best); c > 0 {
				best = strp(v)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil
	}
	return best
}

func (w *Watcher) Round(ctx context.Context) {
	runs, err := w.activeRuns(ctx)
	w.SweepRuns(ctx, runs, err)
}

func (w *Watcher) prune(ctx context.Context, active []string) {
	w.d.RetainRuns(ctx, active)
	live, err := LiveBotIDs(ctx, w.d.Store)
	if err != nil {
		slog.Warn("could not list live bots; per-bot process state not pruned this round", "error", err)
		return
	}
	w.d.RetainBots(ctx, live)
}

func (w *Watcher) SweepRuns(ctx context.Context, runs []db.Run, listErr error) {
	if listErr != nil {
		slog.Warn("could not list active runs, skipping this sweep", "error", listErr)
		return
	}
	active := make([]string, len(runs))
	for i, r := range runs {
		active[i] = r.ID
	}
	w.prune(ctx, active)
	for _, run := range runs {
		if run.State != "running" {
			continue
		}
		w.sweepOne(ctx, run)
	}
}

func (w *Watcher) sweepOne(ctx context.Context, run db.Run) {
	kind, ok := w.botKind(ctx, run.BotID)
	if !ok || run.PaneID == nil {
		return
	}
	if kind == muse.Kind {
		w.sweepMuse(ctx, run)
		return
	}
	if kinds.Harness(kind) != "claude" && kind != "codex" && kind != "grok" && kind != "agy" {
		return
	}
	lines := 80
	if kind == "grok" || kind == "agy" {
		lines = 60
	}
	screen, ok := w.d.ReadPane(ctx, run, lines)
	if !ok {
		return
	}
	w.d.Observe(ctx, run, kind, screen)
	if kind == "grok" || kind == "agy" {
		return
	}
	host, err := w.d.BotHost(ctx, run.BotID)
	if err != nil {
		return
	}
	var seen *string
	var fence ports.HostFence
	if kind == "codex" {
		var prompt *codexupdate.Prompt
		if p, ok := codexupdate.ParsePrompt(screen); ok {
			prompt = &p
		}
		var running *string
		if v, ok := codexupdate.RememberRunningFrom(run.ID, screen, prompt); ok {
			running = &v
		}
		disk, ok := w.d.Disk.Get(ctx, host, "codex")
		if !ok {
			return
		}
		fence = disk.Fence
		seen = codexupdate.Decide(prompt, running, disk.Version, w.ledgerMax(ctx, "codex"), run.UpdateNotice)
	} else {
		var screenNotice *string
		if n, ok := tuiprompts.UpdateNotice(screen); ok {
			screenNotice = &n
		}
		disk, ok := w.d.Disk.Get(ctx, host, "claude")
		if !ok {
			return
		}
		fence = disk.Fence
		diskVersion := disk.Version
		var running, upstream *string
		if v, ok := RunningVersion(run.StatusJSON); ok {
			running = &v
		}
		if v, ok := w.d.ClaudeTarget(host); ok {
			upstream = &v
		}
		seen = ClaudeNotice(screenNotice, diskVersion, running, upstream, run.UpdateNotice)
	}
	w.writeNotice(ctx, run, kind, seen, fence)
}

func (w *Watcher) sweepMuse(ctx context.Context, run db.Run) {
	w.d.MuseJobs(ctx, run)
	running, err := w.d.MuseVersion(ctx, run)
	if err != nil {
		return
	}
	host, err := w.d.BotHost(ctx, run.BotID)
	if err != nil {
		return
	}
	disk, ok := w.d.Disk.Get(ctx, host, muse.Kind)
	if !ok {
		return
	}
	var seen *string
	switch {
	case running == nil:
	case disk.Version == nil:
		seen = run.UpdateNotice
	default:
		if text, ok := muse.InstalledText(*disk.Version, *running); ok {
			seen = &text
		}
	}
	w.writeNotice(ctx, run, muse.Kind, seen, disk.Fence)
}

func (w *Watcher) writeNotice(ctx context.Context, run db.Run, kind string, seen *string, fence ports.HostFence) {
	if equalNotice(seen, run.UpdateNotice) {
		return
	}
	if seen != nil {
		slog.Info("有新版等著處理", "run", run.ID, "bot", run.BotID, "kind", kind)
	}
	var affected int64
	current, err := w.d.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		return w.d.Store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, sqlSetNotice, seen, run.ID, run.UpdateNotice)
			if err != nil {
				return err
			}
			affected, err = res.RowsAffected()
			return err
		})
	})
	if err != nil {
		slog.Warn("could not write update_notice", "run", run.ID, "error", err)
		return
	}
	if !current {
		return
	}
	if affected != 1 {
		slog.Debug("update_notice changed during the sweep; keeping the newer value", "run", run.ID)
		return
	}
	w.d.BotStatus(ctx, run.BotID)
}

func equalNotice(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (w *Watcher) Run(ctx context.Context) {
	for {
		t := time.NewTimer(w.every)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		w.Round(ctx)
	}
}
