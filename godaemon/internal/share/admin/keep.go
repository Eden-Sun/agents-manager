package admin

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type keepKey struct{ host, bot string }

type keepEntry struct {
	mu   chan struct{}
	refs int
}

var (
	keepMu    sync.Mutex
	keepLocks = map[keepKey]*keepEntry{}
)

func keepLock(ctx context.Context, host, botID string) (func(), error) {
	k := keepKey{host, botID}
	keepMu.Lock()
	for key, e := range keepLocks {
		if e.refs == 0 {
			delete(keepLocks, key)
		}
	}
	e, ok := keepLocks[k]
	if !ok {
		e = &keepEntry{mu: make(chan struct{}, 1)}
		keepLocks[k] = e
	}
	e.refs++
	keepMu.Unlock()
	drop := func() {
		keepMu.Lock()
		e.refs--
		keepMu.Unlock()
	}
	select {
	case e.mu <- struct{}{}:
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-e.mu
			drop()
		})
	}, nil
}

func keepLockCount() int {
	keepMu.Lock()
	defer keepMu.Unlock()
	return len(keepLocks)
}

type KeepStore interface {
	QueueKeep(ctx context.Context, host, botID string) error
	ForgetKeep(ctx context.Context, host, botID string) error
	PendingKeeps(ctx context.Context) ([]core.KeepPending, error)
	SettleKeep(ctx context.Context, host, botID string, seq int64) error
	NoteKeepFailure(ctx context.Context, host, botID string, seq int64, errText string) error
	HostOfBot(ctx context.Context, botID string) (*string, error)
	IsActiveShare(ctx context.Context, botID string) (bool, error)
	ShareOutboxes(ctx context.Context) ([][2]string, error)
	RevokeBot(ctx context.Context, botID string) error
	ProjectShareIDs(ctx context.Context, projectID string) ([]string, error)
	RevokeProject(ctx context.Context, projectID string) error
	ProjectRestrictedBots(ctx context.Context, projectID string) ([]string, error)
}

type KeepDeps struct {
	Store KeepStore
	Sites SiteEnv
	Local LocalShare
	Kick  func(botID string)
}

func (d KeepDeps) wired() bool { return d.Store != nil && d.Sites != nil && d.Local != nil }

func queueKeepOrWarn(ctx context.Context, d KeepDeps, host, botID string) {
	if err := d.Store.QueueKeep(ctx, host, botID); err != nil {
		slog.Error("could not record the pending remote keep mark; it will not be retried", "bot", botID, "host", host, "error", err)
	}
}

func setRemoteKeep(ctx context.Context, d KeepDeps, botID string, keep, includeDeleted bool) {
	var s ShareSite
	var err error
	if includeDeleted {
		s, err = ResolveIncludingDeleted(ctx, d.Sites, botID)
	} else {
		s, err = Resolve(ctx, d.Sites, botID)
	}
	switch {
	case err == nil && s.Remote != nil:
		release, lerr := keepLock(ctx, s.Remote.Host, botID)
		if lerr != nil {
			slog.Warn("remote share outbox keep mark skipped: lock wait cancelled", "bot", botID, "error", lerr)
			return
		}
		defer release()
		if err := s.Remote.MarkShareKeep(ctx, keep); err != nil {
			slog.Warn("could not update the remote share outbox keep mark; queued for the periodic pass", "bot", botID, "host", s.Remote.Host, "keep", keep, "error", err)
			queueKeepOrWarn(ctx, d, s.Remote.Host, botID)
			return
		}
		if err := d.Store.ForgetKeep(ctx, s.Remote.Host, botID); err != nil {
			slog.Warn("could not clear the pending remote keep mark", "bot", botID, "error", err)
		}
	case err == nil || errors.Is(err, ErrNotShareBot):
	default:
		host, herr := d.Store.HostOfBot(ctx, botID)
		switch {
		case herr != nil:
			slog.Warn("remote share outbox keep mark not recorded: could not look up the host", "bot", botID, "keep", keep, "error", herr)
		case host != nil && *host != hosts.LocalHost:
			release, lerr := keepLock(ctx, *host, botID)
			if lerr != nil {
				slog.Warn("remote share outbox keep mark skipped: lock wait cancelled", "bot", botID, "error", lerr)
				return
			}
			defer release()
			slog.Warn("remote share outbox keep mark skipped: the host is unreachable or unknown; queued for the periodic pass", "bot", botID, "host", *host, "keep", keep)
			queueKeepOrWarn(ctx, d, *host, botID)
		}
	}
}

func KeepShareOutboxes(ctx context.Context, d KeepDeps) {
	if !d.wired() {
		slog.Warn("could not list share bots to keep their outboxes", "error", errAdminNotWired)
		return
	}
	rows, err := d.Store.ShareOutboxes(ctx)
	if err != nil {
		slog.Warn("could not list share bots to keep their outboxes", "error", err)
		return
	}
	for _, r := range rows {
		if r[1] == hosts.LocalHost {
			d.Local.MarkShareKeep(r[0])
		} else {
			setRemoteKeep(ctx, d, r[0], true, false)
		}
	}
}

func DrainKeepPending(ctx context.Context, d KeepDeps) {
	if !d.wired() {
		slog.Warn("could not list pending remote keep marks", "error", errAdminNotWired)
		return
	}
	rows, err := d.Store.PendingKeeps(ctx)
	if err != nil {
		slog.Warn("could not list pending remote keep marks", "error", err)
		return
	}
	for _, row := range rows {
		conn, ok := d.Sites.HostConn(ctx, row.Host)
		if !ok || conn == nil || !conn.IsConnected() {
			continue
		}
		drainOne(ctx, d, conn, row)
	}
}

func drainOne(ctx context.Context, d KeepDeps, conn *FencedConn, row core.KeepPending) {
	release, err := keepLock(ctx, row.Host, row.BotID)
	if err != nil {
		return
	}
	defer release()
	keep, err := d.Store.IsActiveShare(ctx, row.BotID)
	if err != nil {
		slog.Warn("could not decide the pending remote keep mark; skipped", "bot", row.BotID, "error", err)
		return
	}
	msg, failed := "", true
	home, herr := conn.Home(ctx)
	if herr != nil {
		msg = herr.Error()
	} else {
		inst, hasInst := d.Sites.Instance()
		if site, ok := RemoteSiteAt(conn, row.Host, home, inst, hasInst, row.BotID, ""); !ok {
			msg = "the outbox path cannot be computed"
		} else if err := site.MarkShareKeep(ctx, keep); err != nil {
			msg = err.Error()
		} else {
			failed = false
		}
	}
	if !failed {
		if err := d.Store.SettleKeep(ctx, row.Host, row.BotID, row.Seq); err != nil {
			slog.Warn("could not clear the settled remote keep mark", "bot", row.BotID, "host", row.Host, "error", err)
		}
		return
	}
	slog.Warn("remote share outbox keep mark still pending; retrying on the next pass", "bot", row.BotID, "host", row.Host, "keep", keep, "attempts", row.Attempts+1, "error", msg)
	if err := d.Store.NoteKeepFailure(ctx, row.Host, row.BotID, row.Seq, msg); err != nil {
		slog.Warn("could not record the remote keep mark failure", "bot", row.BotID, "error", err)
	}
}

func KeepNewRemoteShare(ctx context.Context, d KeepDeps, botID string) {
	if !d.wired() {
		slog.Warn("remote share outbox keep mark not recorded", "bot", botID, "error", errAdminNotWired)
		return
	}
	setRemoteKeep(ctx, d, botID, true, false)
}

func (d KeepDeps) kick(botID string) {
	if d.Kick != nil {
		d.Kick(botID)
	}
}

func RevokeBotShare(ctx context.Context, d KeepDeps, botID string) error {
	if !d.wired() {
		return errAdminNotWired
	}
	d.kick(botID)
	if err := d.Store.RevokeBot(ctx, botID); err != nil {
		return err
	}
	d.Local.UnmarkShareKeep(botID)
	setRemoteKeep(ctx, d, botID, false, true)
	return nil
}

func RevokeProjectShares(ctx context.Context, d KeepDeps, projectID string) error {
	if !d.wired() {
		return errAdminNotWired
	}
	ids, err := d.Store.ProjectShareIDs(ctx, projectID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		d.kick(id)
	}
	if err := d.Store.RevokeProject(ctx, projectID); err != nil {
		return err
	}
	restricted, err := d.Store.ProjectRestrictedBots(ctx, projectID)
	if err != nil {
		return err
	}
	for _, id := range restricted {
		d.Local.UnmarkShareKeep(id)
		setRemoteKeep(ctx, d, id, false, true)
	}
	return nil
}

type GuardStore interface {
	IsShareBot(ctx context.Context, botID string) (bool, error)
	ProjectHasLiveShareBot(ctx context.Context, projectID string) (*string, error)
}

func GuardsFromBotPrincipal(ctx context.Context, s GuardStore, method, path string) (string, bool) {
	segs := strings.Split(strings.TrimRight(path, "/"), "/")[1:]
	protected := func(id string) (string, bool) {
		if s == nil {
			return id, true
		}
		share, err := s.IsShareBot(ctx, id)
		if err == nil && !share {
			return "", false
		}
		return id, true
	}
	switch {
	case method == "DELETE" && len(segs) == 3 && segs[0] == "api" && segs[1] == "bots":
		return protected(segs[2])
	case method == "POST" && len(segs) == 4 && segs[0] == "api" && segs[1] == "bots" && segs[3] == "stop":
		return protected(segs[2])
	case method == "DELETE" && len(segs) == 3 && segs[0] == "api" && segs[1] == "projects":
		if s == nil {
			return "", true
		}
		hit, err := s.ProjectHasLiveShareBot(ctx, segs[2])
		if err != nil {
			return "", true
		}
		if hit != nil {
			return *hit, true
		}
		return "", false
	}
	return "", false
}
