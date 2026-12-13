package remotetrash

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/remotepurge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	LocalHost      = "local"
	ExecTimeout    = 30 * time.Second
	RestoreTimeout = 10 * time.Second
	KeepDays       = 7
	MaxBytes       = 2 * 1024 * 1024 * 1024

	guardMkdir = "  [ -e \"$current\" ] || mkdir \"$current\" || trash_untrusted\n"

	restoreFallback = `printf 'AM_NONE\n'`
	idsFallback     = `printf 'AM_IDS_END\n'`
	gcFallback      = `printf 'AM_TRASH_GC 0 0\n'`

	sqlLiveBotsOnHost = "SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id WHERE p.host = ? AND p.handed_off_to IS NULL AND b.deleted_at IS NULL"

	sqlForgetMarksWithoutBackup = "DELETE FROM remote_bot_dir_purges WHERE host = ? AND bot_id IN (SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id " +
		"WHERE p.host = ? AND p.handed_off_to IS NULL AND b.deleted_at IS NULL)"

	gaveUpReason = "remote_restore_gave_up"
	gaveUpKey    = "ops_alert:daemon:remote_restore_gave_up:%s:%s"
	gaveUpDetail = "%s 上的 bot %s 補還原連續失敗 %d 次，已停止自動重試；它的備份留在遠端 bots-trash，沒有過期、也不計入總量。"
	gaveUpAction = "修好遠端的 bots/ 權限或那一段路徑後，手動還原或清掉這份備份。daemon 沒有刪任何檔。"
)

var (
	//go:embed guard.sh.tmpl
	guardTmpl string
	//go:embed restore.sh.tmpl
	restoreTmpl string
	//go:embed ids.sh.tmpl
	idsTmpl string
	//go:embed gc.sh.tmpl
	gcTmpl string
)

func render(tmpl string, kv ...string) string {
	var b strings.Builder
	for i := 0; i < len(tmpl); i++ {
		c := tmpl[i]
		switch {
		case (c == '{' || c == '}') && i+1 < len(tmpl) && tmpl[i+1] == c:
			b.WriteByte(c)
			i++
		case c == '{':
			end := strings.IndexByte(tmpl[i:], '}')
			name := tmpl[i+1 : i+end]
			for j := 0; j+1 < len(kv); j += 2 {
				if kv[j] == name {
					b.WriteString(kv[j+1])
				}
			}
			i += end
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func trashDirFor(home, remoteRoot string) string {
	return home + "/" + remoteRoot + "/bots-trash"
}

func trashRootGuard(home, fallback string, create bool) string {
	mk := ""
	if create {
		mk = guardMkdir
	}
	return render(guardTmpl, "home", hosts.SHQuote(home), "fallback", fallback, "mk", mk)
}

func restoreScript(home, remoteRoot, bot, dir string) string {
	return render(restoreTmpl,
		"d", hosts.SHQuote(dir),
		"t", hosts.SHQuote(trashDirFor(home, remoteRoot)),
		"guard", trashRootGuard(home, restoreFallback, false),
		"id", hosts.SHQuote(bot))
}

func idsScript(home, remoteRoot string) string {
	return render(idsTmpl,
		"t", hosts.SHQuote(trashDirFor(home, remoteRoot)),
		"guard", trashRootGuard(home, idsFallback, false))
}

func gcScript(home, remoteRoot string, cutoff int64, maxKB uint64, known []string) string {
	return render(gcTmpl,
		"t", hosts.SHQuote(trashDirFor(home, remoteRoot)),
		"guard", trashRootGuard(home, gcFallback, false),
		"cutoff", strconv.FormatInt(cutoff, 10),
		"max_kb", strconv.FormatUint(maxKB, 10),
		"known_sh", hosts.SHQuote(strings.Join(known, " ")))
}

func lines(out string) []string {
	parts := strings.SplitAfter(out, "\n")
	if n := len(parts); parts[n-1] == "" {
		parts = parts[:n-1]
	}
	for i, p := range parts {
		if line, ended := strings.CutSuffix(p, "\n"); ended {
			parts[i] = strings.TrimSuffix(line, "\r")
		}
	}
	return parts
}

type Hosts interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Deps struct {
	Store    *db.CoreStore
	Locks    ports.BotLock
	Hosts    Hosts
	Exec     ports.HostExecPort
	Clock    ports.Clock
	Instance string
}

type Trash struct {
	d         Deps
	afterList func(host string)
}

func New(d Deps) *Trash {
	return &Trash{d: d}
}

func (t *Trash) remoteRoot() string {
	return hosts.RemoteRootFor(t.d.Instance, t.d.Instance != "")
}

func (t *Trash) home(ctx context.Context, fence ports.HostFence) (string, error) {
	home, err := t.d.Hosts.Home(ctx, fence)
	if err != nil {
		return "", err
	}
	if home == "" {
		return "", errors.New("remote $HOME is empty")
	}
	return home, nil
}

func (t *Trash) exec(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := t.d.Exec.Exec(ctx, fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		return "", fmt.Errorf("sh failed (exit %d): %s", res.ExitCode, msg)
	}
	return res.Stdout, nil
}

func (t *Trash) botDir(ctx context.Context, fence ports.HostFence, bot ports.BotID) (string, error) {
	if !ports.ValidID(bot) {
		return "", fmt.Errorf("invalid bot id `%s`", bot)
	}
	home, err := t.home(ctx, fence)
	if err != nil {
		return "", err
	}
	return home + "/" + t.remoteRoot() + "/bots/" + bot, nil
}

func (t *Trash) Restore(ctx context.Context, fence ports.HostFence, bot ports.BotID, dir string) (from string, restored bool, err error) {
	home, err := t.home(ctx, fence)
	if err != nil {
		return "", false, err
	}
	out, err := t.exec(ctx, fence, restoreScript(home, t.remoteRoot(), bot, dir), RestoreTimeout)
	if err != nil {
		return "", false, err
	}
	for _, l := range lines(out) {
		if rest, ok := strings.CutPrefix(l, "AM_RESTORED "); ok {
			return strings.TrimSpace(rest), true, nil
		}
	}
	if strings.Contains(out, "AM_KEPT") || strings.Contains(out, "AM_NONE") {
		return "", false, nil
	}
	return "", false, fmt.Errorf("remote restore from bots-trash did not confirm: %s", strings.TrimSpace(out))
}

func (t *Trash) BackedUpIDs(ctx context.Context, fence ports.HostFence) ([]string, error) {
	home, err := t.home(ctx, fence)
	if err != nil {
		return nil, err
	}
	out, err := t.exec(ctx, fence, idsScript(home, t.remoteRoot()), ExecTimeout)
	if err != nil {
		return nil, err
	}
	ls := lines(out)
	if !slices.Contains(ls, "AM_IDS_END") {
		return nil, fmt.Errorf("remote bots-trash listing did not confirm: %s", strings.TrimSpace(out))
	}
	var ids []string
	for _, l := range ls {
		if id, ok := strings.CutPrefix(l, "AM_ID "); ok {
			ids = append(ids, strings.TrimSpace(id))
		}
	}
	return ids, nil
}

func parseGC(out string) (expired, evicted, unknown int, ok bool) {
	for _, l := range lines(out) {
		rest, found := strings.CutPrefix(l, "AM_TRASH_GC ")
		if !found {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 2 {
			return 0, 0, 0, false
		}
		n, err1 := strconv.ParseUint(f[0], 10, 63)
		ev, err2 := strconv.ParseUint(f[1], 10, 63)
		if err1 != nil || err2 != nil {
			return 0, 0, 0, false
		}
		if len(f) > 2 {
			if u, err := strconv.ParseUint(f[2], 10, 63); err == nil {
				unknown = int(u)
			}
		}
		return int(n), int(ev), unknown, true
	}
	return 0, 0, 0, false
}

func (t *Trash) GC(ctx context.Context, fence ports.HostFence, keep time.Duration, maxBytes uint64, known []string) (expired, evicted int, err error) {
	cutoff := max(t.d.Clock.Now().UnixMilli()-keep.Milliseconds(), 0)
	home, err := t.home(ctx, fence)
	if err != nil {
		return 0, 0, err
	}
	out, err := t.exec(ctx, fence, gcScript(home, t.remoteRoot(), cutoff, maxBytes/1024, known), ExecTimeout)
	if err != nil {
		return 0, 0, err
	}
	expired, evicted, unknown, ok := parseGC(out)
	if !ok {
		return 0, 0, fmt.Errorf("remote bots-trash gc did not confirm: %s", strings.TrimSpace(out))
	}
	if unknown > 0 {
		slog.Warn("remote bots-trash entries could not be measured; no size-based eviction this round", "unknown", unknown)
	}
	return expired, evicted, nil
}

func (t *Trash) forget(ctx context.Context, bot ports.BotID, host ports.HostID) {
	remotepurge.Forget(ctx, t.d.Store, bot, host)
}

func (t *Trash) RestoreFor(ctx context.Context, bot ports.BotID) {
	var host string
	err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	if err != nil {
		slog.Warn("could not read the bot's host; remote bots-trash not restored", "bot", bot, "error", err)
		return
	}
	if host == LocalHost {
		return
	}
	fence, err := t.d.Hosts.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		slog.Warn("unknown host; remote bot dir not restored from bots-trash", "host", host, "bot", bot)
		return
	}
	dir, err := t.botDir(ctx, *fence, bot)
	if err != nil {
		slog.Warn("could not resolve remote bot directory for restore", "host", host, "bot", bot, "error", err)
		return
	}
	from, restored, err := t.Restore(ctx, *fence, bot, dir)
	if err != nil {
		slog.Warn("could not restore remote bot config dir from bots-trash", "host", host, "bot", bot, "error", err)
		return
	}
	if restored {
		slog.Info("restored remote bot config dir from bots-trash", "host", host, "bot", bot, "from", from)
	}
	t.forget(ctx, bot, host)
}

type unrestored struct {
	failed map[string]bool
	busy   map[string]bool
	live   map[string]bool
	backed map[string]bool
}

func set(ids []string) map[string]bool {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (t *Trash) liveBots(ctx context.Context, host ports.HostID) ([]string, error) {
	var ids []string
	err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveBotsOnHost, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

func (t *Trash) restorePending(ctx context.Context, host ports.HostID, fence ports.HostFence) *unrestored {
	ids, err := t.liveBots(ctx, host)
	if err != nil {
		slog.Warn("could not list the live bots of the host; pending restores not tried", "host", host, "error", err)
		return nil
	}
	backedIDs, err := t.BackedUpIDs(ctx, fence)
	if err != nil {
		slog.Warn("could not list the remote bots-trash; pending restores not tried", "host", host, "error", err)
		return nil
	}
	if t.afterList != nil {
		t.afterList(host)
	}
	out := &unrestored{failed: map[string]bool{}, busy: map[string]bool{}, live: set(ids), backed: set(backedIDs)}
	for _, id := range ids {
		if out.backed[id] {
			t.restoreOne(ctx, host, fence, id, out)
		}
	}
	t.forgetMarksWithoutBackup(ctx, host, out.backed)
	return out
}

func (t *Trash) restoreOne(ctx context.Context, host ports.HostID, fence ports.HostFence, id string, out *unrestored) {
	var backoff *remotepurge.RestoreBackoffState
	err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		backoff, err = remotepurge.RestoreBackoff(ctx, q, host, id)
		return err
	})
	if err != nil {
		slog.Warn("could not read the restore backoff; not restoring it this round", "host", host, "bot", id, "error", err)
		out.failed[id] = true
		return
	}
	if backoff != nil && (!backoff.Due || backoff.Attempts >= remotepurge.RestoreGiveUpAfter) {
		out.failed[id] = true
		return
	}
	guard, ok := t.d.Locks.TryLockBot(id)
	if !ok {
		out.busy[id] = true
		return
	}
	defer guard.Unlock()
	var bot *db.Bot
	err = t.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err != nil {
		slog.Warn("could not re-read whether a bot is still live; not restoring it", "host", host, "bot", id, "error", err)
		out.failed[id] = true
		return
	}
	if bot == nil || bot.DeletedAt != nil {
		return
	}
	var project *db.Project
	err = t.d.Store.Read(func(q db.CoreConn) (err error) {
		project, err = db.ProjectByID(ctx, q, bot.ProjectID)
		return err
	})
	if err != nil {
		slog.Warn("could not re-read project handoff before restoring; leaving the remote backup untouched", "host", host, "bot", id, "error", err)
		out.failed[id] = true
		return
	}
	if project == nil || project.HandedOffTo != nil {
		return
	}
	dir, err := t.botDir(ctx, fence, id)
	if err != nil {
		slog.Warn("could not resolve remote bot directory for a pending restore", "host", host, "bot", id, "error", err)
		out.failed[id] = true
		return
	}
	from, restored, err := t.Restore(ctx, fence, id, dir)
	if err != nil {
		why := err.Error()
		attempts, dbErr := remotepurge.RecordRestoreFailure(ctx, t.d.Store, host, id, why)
		if dbErr != nil {
			slog.Warn("could not record the restore failure; retrying next round", "host", host, "bot", id, "error", dbErr)
			attempts = 0
		}
		slog.Warn("could not restore a pending remote bot config dir; keeping its bots-trash copy", "host", host, "bot", id, "attempts", attempts, "error", why)
		if attempts == remotepurge.RestoreGiveUpAfter {
			t.giveUpAlert(ctx, host, id, attempts)
		}
		out.failed[id] = true
		return
	}
	if restored {
		slog.Info("restored a pending remote bot config dir from bots-trash", "host", host, "bot", id, "from", from)
	}
	t.clearBackoff(ctx, host, id)
	t.forget(ctx, id, host)
}

func (t *Trash) clearBackoff(ctx context.Context, host ports.HostID, id string) {
	if err := remotepurge.ClearRestoreFailure(ctx, t.d.Store, host, id); err != nil {
		slog.Warn("could not clear the restore backoff mark", "host", host, "bot", id, "error", err)
	}
}

func (t *Trash) giveUpAlert(ctx context.Context, host ports.HostID, id string, attempts int64) {
	key := fmt.Sprintf(gaveUpKey, host, id)
	payload := supervisorinbox.OpsAlertPayload(gaveUpReason, id, map[string]any{}, fmt.Sprintf(gaveUpDetail, host, id, attempts), gaveUpAction)
	if _, _, err := supervisorinbox.PushOpsAlert(ctx, t.d.Store, key, &id, payload); err != nil {
		slog.Warn("could not queue the remote_restore_gave_up ops_alert", "host", host, "bot", id, "error", err)
	}
}

func (t *Trash) forgetMarksWithoutBackup(ctx context.Context, host ports.HostID, backed map[string]bool) {
	stmt := sqlForgetMarksWithoutBackup
	args := []any{host, host}
	if ids := sorted(backed); len(ids) > 0 {
		stmt += " AND bot_id NOT IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ") + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	err := t.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
	if err != nil {
		slog.Warn("could not clear the purge marks of live bots without a bots-trash copy", "host", host, "error", err)
	}
}

func (t *Trash) cleanable(ctx context.Context, u *unrestored) (known []string, guards []ports.BotLockGuard) {
	for _, id := range sorted(u.backed) {
		if u.failed[id] || u.busy[id] {
			continue
		}
		guard, ok := t.d.Locks.TryLockBot(id)
		if !ok {
			continue
		}
		var bot *db.Bot
		err := t.d.Store.Read(func(q db.CoreConn) (err error) {
			bot, err = db.Fetch[db.Bot](ctx, q, id)
			return err
		})
		if err != nil {
			slog.Warn("could not re-read a bot before cleaning its remote bots-trash copy; kept this round", "bot", id, "error", err)
		}
		if err == nil && bot != nil && (bot.DeletedAt != nil || u.live[id]) {
			known = append(known, id)
			guards = append(guards, guard)
			continue
		}
		guard.Unlock()
	}
	return known, guards
}

func (t *Trash) GCHost(ctx context.Context, host ports.HostID) {
	if host == LocalHost {
		return
	}
	fence, err := t.d.Hosts.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	u := t.restorePending(ctx, host, *fence)
	if u == nil {
		slog.Warn("pending remote restores could not be listed; bots-trash not cleaned this round", "host", host)
		return
	}
	if len(u.busy) > 0 {
		slog.Debug("bot lock busy; pending restores wait for the next round, their bots-trash copies are kept", "host", host, "busy", len(u.busy))
	}
	if len(u.failed) > 0 {
		slog.Warn("some pending remote restores failed; their bots-trash copies are kept this round", "host", host, "failed", len(u.failed))
	}
	known, guards := t.cleanable(ctx, u)
	defer func() {
		for _, g := range guards {
			g.Unlock()
		}
	}()
	expired, evicted, err := t.GC(ctx, *fence, KeepDays*24*time.Hour, MaxBytes, known)
	switch {
	case err != nil:
		slog.Warn("could not clean the remote bots-trash", "host", host, "error", err)
	case expired == 0 && evicted == 0:
	case evicted > 0:
		slog.Warn("remote bots-trash is over its size cap; removed the oldest entries", "host", host, "expired", expired, "evicted", evicted)
	default:
		slog.Info("removed expired remote bots-trash entries", "host", host, "expired", expired)
	}
}
