package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	WithdrawnPrefix         = "withdrawn:"
	insertAbsorbWaitSecs    = 600
	msgPlainWithdrawn       = "同一筆排隊 turn 裡另一則派工的依據已失效，整筆撤回：你的派工沒有送出，請重送"
	msgBasisMissing         = "這則派工沒有記下派工依據（升級前排隊的專家派工）：沒有送出，請重送或改送管理者"
	msgDeputyGone           = "副管理者的派工依據已失效（已不是本專案的副管理者，或角色、所屬專案已變更）：這則派工沒有送出，請改送管理者"
	msgReplyGone            = "回覆的依據已失效（對方專家的請求已不在 24 小時內、或已不存在）：這則回覆沒有送出，請改送管理者"
	msgSpecialistGone       = "專家派工的依據已失效（「專家可直接派工給執行者」開關已關、角色或所屬專案已變更）：這則派工沒有送出；請改送管理者"
	msgAlreadyTerminal      = "relay request is already terminal"
	errUndeliverable        = "request could not be delivered"
	errTemporarilyNoDeliver = "request delivery temporarily unavailable"
	msgUserWithdrawn        = "使用者撤回了這則其他 bot 派來的排隊訊息：沒有送出，不會再送。"
)

var (
	errInboxMissing    = errors.New("relay runner: supervisor inbox not wired; refusing to settle without the alert")
	errPrompterMissing = errors.New("relay runner: prompt queue not wired")
	errClusterMissing  = errors.New("relay runner: cluster claimer not wired")
	errAPIBotsMissing  = errors.New("relay runner: api bot port not wired")
)

func isoMillis(t time.Time) string { return rstime.Time{Instant: t}.ISOMillis() }

var (
	chronoMin = time.Date(-262143, 1, 1, 0, 0, 0, 0, time.UTC)
	chronoMax = time.Date(262142, 12, 31, 23, 59, 59, 999_999_999, time.UTC)
)

func ShiftSecs(t time.Time, secs int64) (time.Time, bool) {
	base := t.Unix()
	sum := base + secs
	if (secs > 0 && sum < base) || (secs < 0 && sum > base) {
		return time.Time{}, false
	}
	out := time.Unix(sum, int64(t.Nanosecond())).UTC()
	if out.Before(chronoMin) || out.After(chronoMax) {
		return time.Time{}, false
	}
	return out, true
}

func FollowUntil(notifiedAt string, windowSec int64) (until string, parsed, ok bool) {
	t, parsed := rstime.ParseRFC3339(notifiedAt)
	if !parsed {
		return "", false, false
	}
	if t.Leap && windowSec == 0 {
		return t.ISOMillis(), true, true
	}
	secs := windowSec
	if t.Leap {
		if secs == math.MinInt64 {
			return "", true, false
		}
		secs--
	}
	out, ok := ShiftSecs(t.Instant, secs)
	if !ok {
		return "", true, false
	}
	return isoMillis(out), true, true
}

func WindowCutoff(now time.Time, cfg FollowCfg) (string, bool) {
	if cfg.WindowSec == math.MinInt64 {
		return "", false
	}
	t, ok := ShiftSecs(now, -cfg.WindowSec)
	if !ok {
		return "", false
	}
	return isoMillis(t), true
}

func parseTS(s string) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(s)
	if !ok {
		return time.Time{}, false
	}
	sec, nsec := t.Split()
	return time.Unix(sec, int64(nsec)).UTC(), true
}

func cmpTS(a, b string) int {
	ta, okA := parseTS(a)
	tb, okB := parseTS(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func tsSQL(col string) string {
	return "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', " + col + "), " + col + ")"
}

func fill(tmpl string, parts ...string) string {
	for _, p := range parts {
		tmpl = strings.Replace(tmpl, "{}", p, 1)
	}
	return tmpl
}

func relayAllowedParamsSQL() string {
	return fill(sqlRelayAllowedTmpl, turnctl.RelayAllowedSQL("ra.f", "ra.t", "ra.a"))
}

func secsSince(ts string, now time.Time) (int64, bool) {
	t, ok := rstime.ParseRFC3339(ts)
	if !ok {
		return 0, false
	}
	return rstime.Time{Instant: now}.SecsSince(t), true
}

type sender struct {
	From, To string
	Auth     *string
}

type notice struct{ From, To, Why string }

type Denial struct {
	Reason  string
	request *string
	notify  []notice
}

func (d *Deps) QueueDenial(ctx context.Context, turnID string) (*string, error) {
	den, err := d.Denial(ctx, turnID)
	if err != nil || den == nil {
		return nil, err
	}
	if _, err := d.WithdrawTurn(ctx, turnID, den); err != nil {
		return nil, err
	}
	r := den.Reason
	return &r, nil
}

func (d *Deps) turnSenders(ctx context.Context, turnID string) ([]sender, error) {
	var out []sender
	err := d.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlTurnSenders, turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s sender
			var auth sql.NullString
			if err := rows.Scan(db.StrictDests(&s.From, &s.To, &auth)...); err != nil {
				return err
			}
			s.Auth = ns(auth)
			dup := false
			for _, o := range out {
				if o.From == s.From && o.To == s.To && eqPtr(o.Auth, s.Auth) {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, s)
			}
		}
		return rows.Err()
	})
	return out, err
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func notifyList(senders []sender, failed []notice, except *string) []notice {
	var out []notice
	has := func(f, t string) bool {
		for _, n := range out {
			if n.From == f && n.To == t {
				return true
			}
		}
		return false
	}
	skip := func(f string) bool { return except != nil && *except == f }
	for _, n := range failed {
		if !skip(n.From) && !has(n.From, n.To) {
			out = append(out, n)
		}
	}
	for _, s := range senders {
		if !skip(s.From) && !has(s.From, s.To) {
			out = append(out, notice{From: s.From, To: s.To, Why: msgPlainWithdrawn})
		}
	}
	return out
}

func (d *Deps) Denial(ctx context.Context, turnID string) (*Denial, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	type req struct{ id, from, to, state string }
	var r *req
	if err := d.read(func(q db.CoreConn) error {
		var x req
		found, err := scanOne(ctx, q, sqlDenialRequest, []any{turnID}, &x.id, &x.from, &x.to, &x.state)
		if found {
			r = &x
		}
		return err
	}); err != nil {
		return nil, err
	}
	senders, err := d.turnSenders(ctx, turnID)
	if err != nil {
		return nil, err
	}
	var requester, liveRequest *string
	if r != nil {
		requester = &r.from
		if r.state == "pending" || r.state == "delivered" {
			liveRequest = &r.id
		}
	}
	failed, err := d.basisFailures(ctx, senders)
	if err != nil {
		return nil, err
	}
	if len(failed) > 0 {
		return &Denial{Reason: failed[0].Why, request: liveRequest, notify: notifyList(senders, failed, requester)}, nil
	}
	if r == nil {
		return d.plainDenial(ctx, senders)
	}
	if r.state != "pending" && r.state != "delivered" {
		return &Denial{Reason: msgAlreadyTerminal}, nil
	}
	err = d.allowed(ctx, r.from, r.to, AdmitDeliver)
	if err == nil {
		return nil, nil
	}
	kind, reason := classify(err)
	if kind == DenyUnavailable {
		return nil, errors.New(reason)
	}
	id := r.id
	return &Denial{Reason: reason, request: &id, notify: notifyList(senders, nil, &r.from)}, nil
}

func (d *Deps) basisFailures(ctx context.Context, senders []sender) ([]notice, error) {
	var out []notice
	for _, s := range senders {
		var ok bool
		if err := d.read(func(q db.CoreConn) error {
			var err error
			ok, err = exists(ctx, q, "SELECT "+relayAllowedParamsSQL(), s.From, s.To, nullable(s.Auth))
			return err
		}); err != nil {
			return nil, err
		}
		if ok {
			continue
		}
		why, denied := "", false
		if perr := d.allowed(ctx, s.From, s.To, AdmitDeliver); perr != nil {
			if kind, reason := classify(perr); kind != DenyUnavailable {
				why, denied = reason, true
			}
		}
		if !denied {
			switch {
			case s.Auth == nil:
				why = msgBasisMissing
			case !strings.Contains(*s.Auth, "specialist:") && !strings.Contains(*s.Auth, "deputy:") && strings.Contains(*s.Auth, "reply:"):
				why = msgReplyGone
			case !strings.Contains(*s.Auth, "specialist:"):
				why = msgDeputyGone
			default:
				why = msgSpecialistGone
			}
		}
		out = append(out, notice{From: s.From, To: s.To, Why: why})
	}
	return out, nil
}

const sqlExpertInternal = "SELECT p.id FROM bots f JOIN bots t ON t.project_id=f.project_id JOIN projects p ON p.id=t.project_id WHERE f.id=? AND t.id=? AND p.mode='expert'"

func (d *Deps) expertInternal(ctx context.Context, from, to string) bool {
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var pid string
		var err error
		found, err = scanOne(ctx, q, sqlExpertInternal, []any{from, to}, &pid)
		return err
	}); err != nil {
		return true
	}
	return found
}

func (d *Deps) plainDenial(ctx context.Context, senders []sender) (*Denial, error) {
	for _, s := range senders {
		if !d.expertInternal(ctx, s.From, s.To) {
			continue
		}
		err := d.allowed(ctx, s.From, s.To, AdmitDeliver)
		if err == nil {
			continue
		}
		kind, reason := classify(err)
		if kind == DenyUnavailable {
			return nil, errors.New(reason)
		}
		failed := []notice{{From: s.From, To: s.To, Why: reason}}
		return &Denial{Reason: reason, notify: notifyList(senders, failed, nil)}, nil
	}
	return nil, nil
}

func (d *Deps) WithdrawTurn(ctx context.Context, turnID string, den *Denial) (bool, error) {
	if err := d.ready(); err != nil {
		return false, err
	}
	if den == nil {
		return false, errors.New("relay withdraw: nil denial")
	}
	var revoked *queue.Revoked
	key := WithdrawnPrefix + turnID
	err := d.write(ctx, func(q db.CoreConn) error {
		var err error
		revoked, err = queue.RevokeQueuedTurnTx(ctx, q, ports.TurnID(turnID), den.Reason)
		if err != nil || revoked == nil {
			return err
		}
		if den.request != nil {
			if _, err := q.ExecContext(ctx, sqlWithdrawRequest, den.Reason, *den.request); err != nil {
				return err
			}
		}
		for _, n := range den.notify {
			inserted, err := execN(ctx, q, sqlWithdrawInsert, db.NewULID(), n.From, n.To, key, n.Why, db.Now())
			if err != nil {
				return err
			}
			if inserted != 0 {
				continue
			}
			same, err := exists(ctx, q, sqlWithdrawSame, n.From, n.To, key)
			if err != nil {
				return err
			}
			if !same {
				return fmt.Errorf("withdrawal record %s collides with an unrelated request; turn left queued", key)
			}
		}
		return nil
	})
	if err != nil || revoked == nil {
		return false, err
	}
	if d.Announce != nil {
		d.Announce.AnnounceRevoked(ctx, ports.TurnID(turnID), *revoked)
	} else {
		slog.Warn("relay withdraw: revoked turn not announced (announcer not wired)", "turn", turnID)
	}
	return true, nil
}

func (d *Deps) WithdrawTurnByUser(ctx context.Context, turnID string) (bool, error) {
	if err := d.ready(); err != nil {
		return false, err
	}
	lane, err := func() (*string, error) {
		var got *string
		err := d.read(func(q db.CoreConn) error {
			var err error
			got, err = optString(ctx, q, "SELECT queue_class FROM turns WHERE id=?", turnID)
			return err
		})
		return got, err
	}()
	if err != nil {
		return false, err
	}
	if lane == nil || *lane != string(ports.QueueClassRelay) {
		return false, nil
	}
	senders, err := d.turnSenders(ctx, turnID)
	if err != nil {
		return false, err
	}
	notify := notifyList(senders, nil, nil)
	key := WithdrawnPrefix + turnID
	var revoked *queue.Revoked
	err = d.write(ctx, func(q db.CoreConn) error {
		var err error
		revoked, err = queue.RevokeQueuedTurnTx(ctx, q, ports.TurnID(turnID), msgUserWithdrawn)
		if err != nil || revoked == nil {
			return err
		}
		if _, err := q.ExecContext(ctx, sqlWithdrawAll, msgUserWithdrawn, turnID); err != nil {
			return err
		}
		for _, n := range notify {
			inserted, err := execN(ctx, q, sqlWithdrawInsert, db.NewULID(), n.From, n.To, key, msgUserWithdrawn, db.Now())
			if err != nil {
				return err
			}
			if inserted != 0 {
				continue
			}
			same, err := exists(ctx, q, sqlWithdrawSame, n.From, n.To, key)
			if err != nil {
				return err
			}
			if !same {
				return fmt.Errorf("withdrawal record %s collides with an unrelated request; turn left queued", key)
			}
		}
		return nil
	})
	if err != nil || revoked == nil {
		return false, err
	}
	if d.Announce != nil {
		d.Announce.AnnounceRevoked(ctx, ports.TurnID(turnID), *revoked)
	} else {
		slog.Warn("relay withdraw: revoked turn not announced (announcer not wired)", "turn", turnID)
	}
	return true, nil
}

func OriginRequestFor(ctx context.Context, q db.CoreConn, fromBot string) (*string, error) {
	return optString(ctx, q, sqlOriginRequest, fromBot)
}

func (d *Deps) Sweep(ctx context.Context) {
	if err := d.ready(); err != nil {
		slog.Warn("relay request sweep failed", "error", err)
		return
	}
	if err := d.write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlSweepProcessed, db.Now())
		return err
	}); err != nil {
		slog.Warn("relay notification processing reconciliation failed", "error", err)
	}
	var ids []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		ids, err = strings1(ctx, q, sqlSweepIDs)
		return err
	}); err != nil {
		slog.Warn("relay request sweep failed", "error", err)
		return
	}
	for _, id := range ids {
		if err := d.reconcile(ctx, id); err != nil {
			slog.Warn("relay request reconciliation failed", "request", id, "error", err)
		}
	}
	d.followupSweep(ctx, FollowCfgFromEnv())
}

type FollowCfg struct {
	WindowSec int64
	MergeSec  int64
}

func LongRunningThresholdFromEnv() time.Duration {
	v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("AM_RELAY_LONG_RUNNING_SEC")), 10, 64)
	if err != nil || v <= 0 {
		return time.Hour
	}
	return time.Duration(v) * time.Second
}

func FollowCfgFromEnv() FollowCfg {
	get := func(k string, def int64) int64 {
		v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(k)), 10, 64)
		if err != nil || v < 0 {
			return def
		}
		return v
	}
	return FollowCfg{WindowSec: get("AM_RELAY_FOLLOWUP_SEC", 7200), MergeSec: get("AM_RELAY_FOLLOWUP_MERGE_SEC", 120)}
}

type ownTurn struct {
	ID, Status, CreatedAt string
	Correction            bool
}

type followScan struct {
	Ended          bool
	Own            []ownTurn
	NoticedThrough *string
	Notices        int64
	LastNoticeAt   *string
}

func (d *Deps) followScan(ctx context.Context, id, from, to, turn string) (followScan, error) {
	var created *string
	var liveBot *string
	var stoppedRun *string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		if liveBot, err = optString(ctx, q, `SELECT id FROM bots WHERE id = ? AND deleted_at IS NULL`, to); err != nil {
			return err
		}
		if liveBot == nil {
			return nil
		}
		if stoppedRun, err = optString(ctx, q, `SELECT r.id FROM turns t JOIN runs r ON r.id = t.run_id WHERE t.id = ? AND r.state != 'running'`, turn); err != nil {
			return err
		}
		if stoppedRun != nil {
			return nil
		}
		created, err = optString(ctx, q, sqlTurnCreated, turn)
		return err
	}); err != nil {
		return followScan{}, err
	}
	if liveBot == nil || stoppedRun != nil || created == nil {
		return followScan{Ended: true}, nil
	}
	bound := *created
	if t, ok := parseTS(*created); ok {
		bound = isoMillis(t)
	}
	type row struct {
		id, status, at, origin, class string
		crid                          *string
		users                         int64
		relayFrom                     *string
		bound                         int64
		mixed                         int64
	}
	var rows []row
	if err := d.read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(ctx, fill(sqlFollowRowsTmpl, tsSQL("t.created_at"), tsSQL("t.created_at")), from, to, turn, bound)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			var crid, relayFrom sql.NullString
			if err := rs.Scan(db.StrictDests(&r.id, &r.status, &r.at, &r.origin, &crid, &r.class, &r.users, &relayFrom, &r.bound, &r.mixed)...); err != nil {
				return err
			}
			r.crid = ns(crid)
			r.relayFrom = ns(relayFrom)
			rows = append(rows, r)
		}
		return rs.Err()
	}); err != nil {
		return followScan{}, err
	}
	var scan followScan
	for _, r := range rows {
		if r.origin == "external" && r.crid != nil {
			if link, ok := strings.CutPrefix(*r.crid, muse.StopFollowupPrefix); ok {
				if parent, _, ok := strings.Cut(link, ":"); ok {
					if parent == turn {
						scan.Own = append(scan.Own, ownTurn{ID: r.id, Status: r.status, CreatedAt: r.at, Correction: true})
					}
					continue
				}
			}
		}
		if r.crid != nil && isHousekeepingCrid(*r.crid) {
			continue
		}
		if scan.Ended || cmpTS(r.at, *created) == 0 {
			continue
		}
		self := r.origin == "external" && r.crid == nil && r.class == "user" && r.users == 0
		if !self {
			own, err := d.relayResultOfOwnChild(ctx, to, r.crid, *created, r.id)
			if err != nil {
				return followScan{}, err
			}
			self = own
		}
		boundToRequest := r.bound > 0 || (r.crid != nil && strings.HasPrefix(*r.crid, "relay-request:"))
		if !self && !boundToRequest && r.mixed == 0 && r.class == "relay" && r.relayFrom != nil && *r.relayFrom == from {
			self = true
		}
		if !self {
			scan.Ended = true
			continue
		}
		scan.Own = append(scan.Own, ownTurn{ID: r.id, Status: r.status, CreatedAt: r.at})
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, from)
	if err != nil {
		return followScan{}, err
	}
	type nrow struct{ crid, at string }
	var notices []nrow
	if err := d.read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(ctx, fill(sqlFollowNoticesTmpl, tsSQL("created_at")), conv, "relay-result:"+id+":f:%")
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var n nrow
			if err := rs.Scan(db.StrictDests(&n.crid, &n.at)...); err != nil {
				return err
			}
			notices = append(notices, n)
		}
		return rs.Err()
	}); err != nil {
		return followScan{}, err
	}
	scan.Notices = int64(len(notices))
	if len(notices) > 0 {
		last := notices[len(notices)-1]
		through := last.crid[strings.LastIndex(last.crid, ":")+1:]
		at := last.at
		scan.NoticedThrough, scan.LastNoticeAt = &through, &at
	}
	return scan, nil
}

func isHousekeepingCrid(crid string) bool {
	return db.IsKeepWarmCrid(crid) || strings.HasPrefix(crid, "bg-stuck:") || strings.HasPrefix(crid, "ledger-reminder:") || strings.HasPrefix(crid, "daemon-swap-probe-") || strings.HasPrefix(crid, "relay-request-stuck:") || strings.HasPrefix(crid, "relay-request-long:")
}

func (d *Deps) relayResultOfOwnChild(ctx context.Context, to string, crid *string, created string, turnID string) (bool, error) {
	if crid != nil {
		if rest, ok := strings.CutPrefix(*crid, "relay-result:"); ok {
			child, _, _ := strings.Cut(rest, ":")
			var at *string
			if err := d.read(func(q db.CoreConn) error {
				var err error
				at, err = optString(ctx, q, sqlChildRequestAt, child, to)
				return err
			}); err != nil {
				return false, err
			}
			if at != nil && cmpTS(*at, created) >= 0 {
				return true, nil
			}
		}
	}
	var merged []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		merged, err = strings1(ctx, q, sqlMergedChildAt, turnID, to)
		return err
	}); err != nil {
		return false, err
	}
	for _, at := range merged {
		if cmpTS(at, created) >= 0 {
			return true, nil
		}
	}
	return false, nil
}

func (d *Deps) FollowupView(ctx context.Context, id, from, to string, turn, notifiedAt *string, cfg FollowCfg) map[string]any {
	if turn == nil || notifiedAt == nil || d.ready() != nil {
		return nil
	}
	now := time.Now()
	age, ok := secsSince(*notifiedAt, now)
	if !ok {
		return nil
	}
	until, _, ok := FollowUntil(*notifiedAt, cfg.WindowSec)
	if !ok {
		return nil
	}
	scan, err := d.followScan(ctx, id, from, to, *turn)
	if err != nil {
		return nil
	}
	state := "waiting"
	switch {
	case scan.Ended:
		state = "ended"
	case age > cfg.WindowSec:
		state = "expired"
	}
	return map[string]any{"state": state, "notices": 1 + scan.Notices, "until": until}
}

func (d *Deps) followupSweep(ctx context.Context, cfg FollowCfg) {
	cutoff, ok := WindowCutoff(time.Now(), cfg)
	if !ok {
		slog.Warn("relay followup sweep skipped: window is outside chrono's range", "window_sec", cfg.WindowSec)
		return
	}
	var ids []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		ids, err = strings1(ctx, q, fill(sqlFollowupIDsTmpl, tsSQL("notified_at")), cutoff)
		return err
	}); err != nil {
		slog.Warn("relay followup sweep failed", "error", err)
		return
	}
	for _, id := range ids {
		if err := d.followup(ctx, id, cfg); err != nil {
			slog.Warn("relay followup failed", "request", id, "error", err)
		}
	}
}

func (d *Deps) followup(ctx context.Context, id string, cfg FollowCfg) error {
	unlock, ok := d.Locks.TryLock("relay-request:" + id)
	if !ok {
		return nil
	}
	defer unlock()
	var from, to, state string
	var turnN, notifiedN sql.NullString
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlFollowRow, []any{id}, &from, &to, &turnN, &state, &notifiedN)
		return err
	}); err != nil {
		return err
	}
	if !found || !turnN.Valid || !notifiedN.Valid {
		return nil
	}
	turn, notifiedAt := turnN.String, notifiedN.String
	now := time.Now()
	if age, ok := secsSince(notifiedAt, now); state != "notified" || !ok || age > cfg.WindowSec {
		return nil
	}
	scan, err := d.followScan(ctx, id, from, to, turn)
	if err != nil {
		return err
	}
	var throughAt *string
	if scan.NoticedThrough != nil {
		if err := d.read(func(q db.CoreConn) error {
			var err error
			throughAt, err = optString(ctx, q, sqlTurnCreated, *scan.NoticedThrough)
			return err
		}); err != nil {
			return err
		}
	}
	var pending []ownTurn
	afterCursor := false
	for _, t := range scan.Own {
		if scan.NoticedThrough != nil && t.ID == *scan.NoticedThrough {
			afterCursor = true
			continue
		}
		if throughAt == nil {
			pending = append(pending, t)
		} else if order := cmpTS(t.CreatedAt, *throughAt); order > 0 || order == 0 && t.Correction && afterCursor {
			pending = append(pending, t)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	for _, t := range pending {
		if t.Status == "queued" || t.Status == "in_flight" {
			return nil
		}
	}
	if scan.LastNoticeAt != nil {
		if s, ok := secsSince(*scan.LastNoticeAt, now); ok && s < cfg.MergeSec {
			return nil
		}
	}
	last := pending[len(pending)-1]
	conv, err := db.EnsureConversationID(ctx, d.Store, from)
	if err != nil {
		return err
	}
	key := "relay-result:" + id + ":f:" + last.ID
	seq := scan.Notices + 2
	var dup bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		dup, err = exists(ctx, q, sqlNoticeExists, conv, key)
		return err
	}); err != nil || dup {
		return err
	}
	if d.allowed(ctx, from, to, AdmitResultNotice) != nil {
		return nil
	}
	if running, err := d.runningRun(ctx, from); err != nil || !running {
		return err
	}
	var slotBusy bool
	var kind string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		if slotBusy, err = exists(ctx, q, sqlSlotBusy, conv, key); err != nil || slotBusy {
			return err
		}
		return scanRequired(ctx, q, sqlBotKind, []any{from}, &kind)
	}); err != nil || slotBusy {
		return err
	}
	answer := ""
	silent := 0
	var chosen *string
	chosenTurn := ""
	var correction bool
	for i := len(pending) - 1; i >= 0; i-- {
		var status string
		var reply sql.NullString
		if err := d.read(func(q db.CoreConn) error {
			return scanRequired(ctx, q, fill(sqlStatusReplyTmpl, db.TurnReplyContentSQL("t.id")), []any{pending[i].ID}, &status, &reply)
		}); err != nil {
			return err
		}
		if chosen == nil && answer == "" && status == "failed" {
			answer = "目標自行接續的回合失敗；沒有可確認的完整回覆。"
			continue
		}
		usable := reply.Valid && strings.TrimSpace(reply.String) != "" && !(status == "completed_fallback" && ToolLogOnly(reply.String))
		switch {
		case usable && chosen == nil && answer == "":
			r := reply.String
			chosen = &r
			chosenTurn = pending[i].ID
			correction = pending[i].Correction
		case usable:
		default:
			silent++
		}
	}
	if chosen != nil {
		if correction {
			var mixed bool
			if err := d.read(func(q db.CoreConn) error {
				var err error
				mixed, err = exists(ctx, q, db.MixedTurnInputSQL, turn)
				return err
			}); err != nil || mixed {
				return err
			}
		}
		var orig, prev *string
		if err := d.read(func(q db.CoreConn) error {
			var err error
			if orig, err = optString(ctx, q, fill(sqlReplyOfTmpl, db.TurnReplyContentSQL("?")), turn); err != nil {
				return err
			}
			prev, err = optString(ctx, q, sqlPrevNotice, conv, "relay-result:"+id+":f:%")
			if err == nil && correction && prev == nil {
				prev, err = optString(ctx, q, sqlNoticeText, id)
			}
			return err
		}); err != nil {
			return err
		}
		if correction && prev != nil && noticeIncludesReply(*prev, id, *chosen, kind) || !correction && IsRepeat(*chosen, []*string{orig, prev}) {
			return nil
		}
		limit := lcaux.NoticeReplyLimit(kind)
		excerpt := takeRunes(*chosen, limit)
		if utf8.RuneCountInString(*chosen) > limit {
			excerpt += lcaux.ResultClipHint(utf8.RuneCountInString(*chosen), id, chosenTurn)
		}
		fence := lcaux.FenceFor(excerpt)
		extra := ""
		if silent > 0 {
			extra = fmt.Sprintf("%s%d%s\n", noticeSilentPrefix, silent, noticeSilentSuffix)
		}
		answer = fmt.Sprintf("%s%d%s\n%s%s\n%stext\n%s\n%s", noticePrefaceFollowupPrefix, len(pending), noticePrefaceFollowupSuffix, extra, noticeMarkerLine, fence, excerpt, fence)
	} else if answer == "" {
		return nil
	}
	until, parsed, ok := FollowUntil(notifiedAt, cfg.WindowSec)
	if !parsed {
		return fmt.Errorf("relay followup: notified_at %q is not RFC 3339", notifiedAt)
	}
	if !ok {
		return fmt.Errorf("relay followup: %s plus %d s is outside chrono's range", notifiedAt, cfg.WindowSec)
	}
	text := fmt.Sprintf("[daemon 請求結果通知（後續，第 %d 則，最終：否），不是新請求] request_id=%s\n%s\n仍會追蹤目標接續的回合，直到目標開始新工作或 %s。\n\n%s", seq, id, answer, until, lcaux.NoticeEnd)
	if d.Prompter == nil {
		return errPrompterMissing
	}
	t := to
	if _, err := d.Prompter.PromptQueueIfBusy(ctx, from, text, key, nil, RelaySrc{From: &t, DaemonNotice: true}); err != nil {
		slog.Warn("relay followup notice not accepted; retrying next sweep", "request", id)
	}
	return nil
}

func takeRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func scanRequired(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) error {
	found, err := scanOne(ctx, q, stmt, args, dest...)
	if err == nil && !found {
		return sql.ErrNoRows
	}
	return err
}

func (d *Deps) runningRun(ctx context.Context, bot string) (bool, error) {
	var run *db.Run
	err := d.read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run != nil && run.State == "running", err
}

func normWS(s string) string { return strings.Join(strings.Fields(s), " ") }

var toolLogMarks = [18]string{"●", "⏺", "✓", "✔", "✗", "└", "│", "⎿", "├", "$ ", "> ", "Ran ", "Running", "Read ", "Edited", "Wrote", "Searched", "Tool"}

func ToolLogOnly(s string) bool {
	any := false
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		any = true
		hit := false
		for _, m := range toolLogMarks {
			if strings.HasPrefix(l, m) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return any
}

func IsRepeat(reply string, prev []*string) bool {
	cur := normWS(reply)
	if cur == "" {
		return true
	}
	r := []rune(cur)
	tail := string(r[max(0, len(r)-200):])
	for _, p := range prev {
		if p == nil {
			continue
		}
		np := normWS(*p)
		if np == cur || strings.Contains(np, tail) {
			return true
		}
	}
	return false
}

const stuckPendingAfter = 15 * time.Minute

func (d *Deps) waitStuck(ctx context.Context, id, from, to, reason string) error {
	if err := d.exec(ctx, sqlWaitReason, reason, id, reason); err != nil {
		return err
	}
	var created, alerted sql.NullString
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlStuckRow, []any{id}, &created, &alerted)
		return err
	}); err != nil {
		return err
	}
	if !found || alerted.Valid || !created.Valid {
		return nil
	}
	t, ok := parseTS(created.String)
	if !ok || time.Since(t) < stuckPendingAfter {
		return nil
	}
	if err := d.alert(ctx, "relay_request_stuck", "relay_request_stuck:", id, from, to); err != nil {
		return err
	}
	if err := d.stuckNotice(ctx, id, from, to, reason, time.Since(t)); err != nil {
		return err
	}
	return d.exec(ctx, sqlMarkStuckAlerted, db.Now(), id)
}

var errStuckNoticeRetry = errors.New("relay request stuck notice not accepted yet")

func (d *Deps) stuckNotice(ctx context.Context, id, from, to, reason string, waited time.Duration) error {
	if d.Prompter == nil {
		return errPrompterMissing
	}
	name := to
	if err := d.read(func(q db.CoreConn) error {
		var err error
		var n *string
		n, err = optString(ctx, q, sqlBotName, to)
		if err == nil && n != nil {
			name = *n
		}
		return err
	}); err != nil {
		return err
	}
	text := fmt.Sprintf("[daemon 派工卡住通知，不是新請求] request_id=%s\n目標=%s 已等待 %s\n原因：%s\n請求仍為 pending，目標恢復後會繼續嘗試送出。\n\n%s", id, name, stuckWaitText(waited), reason, lcaux.NoticeEnd)
	key := "relay-request-stuck:" + id
	tt := to
	_, perr := d.Prompter.PromptQueueIfBusy(ctx, from, text, key, nil, RelaySrc{From: &tt, DaemonNotice: true})
	if perr == nil {
		return nil
	}
	if errors.Is(perr, ErrNotWired) {
		return perr
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, from)
	if err != nil {
		return err
	}
	var hasTurn bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		hasTurn, err = exists(ctx, q, sqlNoticeExists, conv, key)
		return err
	}); err != nil {
		return err
	}
	if hasTurn {
		return nil
	}
	var lc *ports.LcError
	if errors.As(perr, &lc) && (lc.Kind == ports.LcConflict || lc.Kind == ports.LcUnavailable) {
		return errStuckNoticeRetry
	}
	slog.Warn("relay stuck notice not accepted", "request", id, "error", perr)
	return nil
}

func (d *Deps) checkLongRunning(ctx context.Context, id, from, to, turn string) error {
	threshold := LongRunningThresholdFromEnv()
	var created *string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		created, err = optString(ctx, q, sqlTurnDeliveredAt, turn)
		return err
	}); err != nil {
		return err
	}
	if created == nil {
		return nil
	}
	t0, ok := parseTS(*created)
	if !ok {
		return nil
	}
	elapsed := time.Since(t0)
	tier := 0
	switch {
	case elapsed >= 2*threshold:
		tier = 2
	case elapsed >= threshold:
		tier = 1
	default:
		return nil
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, from)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("relay-request-long:%s:%d", id, tier)
	var sent bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		sent, err = exists(ctx, q, sqlNoticeExists, conv, key)
		return err
	}); err != nil {
		return err
	}
	if sent {
		return nil
	}
	if tier == 1 {
		var tier2Sent bool
		if err := d.read(func(q db.CoreConn) error {
			var err error
			tier2Sent, err = exists(ctx, q, sqlNoticeExists, conv, fmt.Sprintf("relay-request-long:%s:2", id))
			return err
		}); err != nil {
			return err
		}
		if tier2Sent {
			return nil
		}
	}
	if err := d.alert(ctx, "relay_request_long_running", fmt.Sprintf("relay_request_long_running:%d:", tier), id, from, to); err != nil {
		return err
	}
	return d.longRunningNotice(ctx, id, from, to, turn, tier, elapsed)
}

func (d *Deps) longRunningNotice(ctx context.Context, id, from, to, turn string, tier int, elapsed time.Duration) error {
	if d.Prompter == nil {
		return errPrompterMissing
	}
	name := to
	if err := d.read(func(q db.CoreConn) error {
		var err error
		var n *string
		n, err = optString(ctx, q, sqlBotName, to)
		if err == nil && n != nil {
			name = *n
		}
		return err
	}); err != nil {
		return err
	}
	checkLine := "查看狀態：agm requests --open"
	var agentName *string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		agentName, err = optString(ctx, q, sqlTurnAgentName, turn)
		return err
	}); err != nil {
		return err
	}
	if agentName != nil && strings.TrimSpace(*agentName) != "" {
		checkLine = fmt.Sprintf("查看它的最新回覆與狀態：herdr agent read %s --lines 200", strings.TrimSpace(*agentName))
	}
	text := fmt.Sprintf("[daemon 派工執行過久通知，不是新請求] request_id=%s\n目標=%s 已執行 %s，仍在執行中\n請求仍為 delivered，目標尚未回覆。\n%s\n\n%s", id, name, stuckWaitText(elapsed), checkLine, lcaux.NoticeEnd)
	key := fmt.Sprintf("relay-request-long:%s:%d", id, tier)
	tt := to
	_, perr := d.Prompter.PromptQueueIfBusy(ctx, from, text, key, nil, RelaySrc{From: &tt, DaemonNotice: true})
	if perr == nil {
		return nil
	}
	if errors.Is(perr, ErrNotWired) {
		return perr
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, from)
	if err != nil {
		return err
	}
	var hasTurn bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		hasTurn, err = exists(ctx, q, sqlNoticeExists, conv, key)
		return err
	}); err != nil {
		return err
	}
	if hasTurn {
		return nil
	}
	var lc *ports.LcError
	if errors.As(perr, &lc) && (lc.Kind == ports.LcConflict || lc.Kind == ports.LcUnavailable) {
		return errStuckNoticeRetry
	}
	slog.Warn("relay long-running notice not accepted", "request", id, "tier", tier, "error", perr)
	return nil
}

func stuckWaitText(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d 分鐘", int64(d.Minutes()))
	}
	return fmt.Sprintf("%d 小時 %d 分鐘", int64(d.Hours()), int64(d.Minutes())%60)
}

func (d *Deps) alert(ctx context.Context, reason, keyPrefix, id, from, to string) error {
	if d.Inbox == nil {
		return errInboxMissing
	}
	payload := map[string]any{"source": "daemon", "reason": reason, "request_id": id, "subject": to}
	f := from
	return d.Inbox.PushInbox(ctx, keyPrefix+id, "ops_alert", nil, &f, nil, payload)
}

func (d *Deps) exec(ctx context.Context, stmt string, args ...any) error {
	return d.write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
}

func (d *Deps) existingTurn(ctx context.Context, bot, key string) (*string, error) {
	var out *string
	err := d.read(func(q db.CoreConn) error {
		var err error
		out, err = optString(ctx, q, sqlExistingTurn, bot, key)
		return err
	})
	return out, err
}

func permanentLc(err error) bool {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return false
	}
	k := lc.Kind
	return k == ports.LcBad || k == ports.LcBadValue || k == ports.LcNotFound || k == ports.LcForbidden
}

func (d *Deps) deliveryFailed(ctx context.Context, id, from, to string, attempts int64, permanent bool) error {
	if permanent || attempts >= 3 {
		if err := d.alert(ctx, "relay_request_undeliverable", "relay_request_undeliverable:", id, from, to); err != nil {
			return err
		}
		return d.exec(ctx, sqlFailUndeliverable, errUndeliverable, id)
	}
	return d.exec(ctx, sqlAttemptPlus, errTemporarilyNoDeliver, id)
}

func (d *Deps) reconcile(ctx context.Context, id string) error {
	unlock, ok := d.Locks.TryLock("relay-request:" + id)
	if !ok {
		return nil
	}
	defer unlock()
	var from, to, text, attachments, state string
	var turnN, failureN, redirectedN sql.NullString
	var attempts int64
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlReconcileRow, []any{id}, &from, &to, &text, &attachments, &turnN, &state, &attempts, &failureN, &redirectedN)
		return err
	}); err != nil || !found {
		return err
	}
	turn, failure, redirectedFrom := ns(turnN), ns(failureN), ns(redirectedN)
	if state == "pending" || state == "delivered" {
		if turn == nil {
			next, done, err := d.deliver(ctx, id, from, &to, text, attachments, state, attempts, redirectedFrom)
			if err != nil || done {
				return err
			}
			turn = next
		}
		if turn == nil {
			return nil
		}
		var status, delivery string
		var verified int64
		var runID, completed sql.NullString
		var ok bool
		if err := d.read(func(q db.CoreConn) error {
			var err error
			ok, err = scanOne(ctx, q, sqlTargetTurn, []any{*turn}, &status, &delivery, &verified, &runID, &completed)
			return err
		}); err != nil || !ok {
			return err
		}
		answered := status == "completed" || status == "completed_fallback" || status == "failed"
		next := "pending"
		switch {
		case answered:
			next = "answered"
		case status != "queued" && delivery == "ok" && verified == 1:
			next = "delivered"
		}
		if err := d.exec(ctx, sqlAdvance, *turn, ns(runID), next, answered, answered, ns(completed), db.Now(), id); err != nil {
			return err
		}
		if !answered && next == "delivered" {
			if err := d.checkLongRunning(ctx, id, from, to, *turn); err != nil {
				return err
			}
		}
		if !answered {
			return nil
		}
	}
	return d.notifyResult(ctx, id, from, to, turn, state, attempts, failure)
}

func (d *Deps) deliver(ctx context.Context, id, from string, to *string, text, attachments, state string, attempts int64, redirectedFrom *string) (*string, bool, error) {
	var files []string
	if err := serdejson.UnmarshalString(attachments, &files); err != nil {
		return nil, true, err
	}
	key := "relay-request:" + id
	text = d.Decorate(ctx, text, redirectedFrom)
	existing, err := d.existingTurn(ctx, *to, key)
	if err != nil {
		return nil, true, err
	}
	if existing == nil && state == "delivered" {
		return nil, true, d.exec(ctx, sqlMarkUnavailable, db.Now(), id)
	}
	var cluster *string
	if err := d.read(func(q db.CoreConn) error {
		var c sql.NullString
		if err := scanRequired(ctx, q, sqlCluster, []any{id}, &c); err != nil {
			return err
		}
		cluster = ns(c)
		return nil
	}); err != nil {
		return nil, true, err
	}
	if cluster != nil && existing == nil && state == "pending" {
		if d.Clusters == nil {
			return nil, true, errClusterMissing
		}
		target, err := d.Clusters.ClaimTarget(ctx, id, *to, *cluster)
		if errors.Is(err, ports.ErrClaimCollision) {
			if werr := d.waitStuck(ctx, id, from, *to, "cluster target claim collision"); werr != nil {
				return nil, true, werr
			}
			return nil, true, nil
		}
		if err != nil {
			return nil, true, err
		}
		if target == nil {
			if werr := d.waitStuck(ctx, id, from, *to, "cluster: no member available"); werr != nil {
				return nil, true, werr
			}
			return nil, true, nil
		}
		*to = *target
	}
	var relayAuth *string
	if existing == nil {
		basis, err := d.basis(ctx, from, *to, AdmitDeliver)
		if err != nil {
			kind, reason := classify(err)
			if kind == DenyUnavailable {
				return nil, true, errors.New(reason)
			}
			return nil, true, d.exec(ctx, sqlFailPending, reason, id)
		}
		relayAuth = basis
	}
	var toKind *string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		toKind, err = optString(ctx, q, sqlBotKind, *to)
		return err
	}); err != nil {
		return nil, true, err
	}
	isAPI := toKind != nil && kinds.IsAPI(*toKind)
	if isAPI && existing == nil {
		if d.APIBots == nil {
			return nil, true, errAPIBotsMissing
		}
		reached, capUSD, spentUSD, err := d.APIBots.TotalCapReached(CapWaitContext(ctx), *toKind)
		if err != nil {
			return nil, true, CapUnreadable(ctx, d.Store, id)
		}
		if reached {
			return nil, true, d.exec(ctx, sqlFailPending, "api_total_cap_reached:cap="+capUSD+":spent="+spentUSD, id)
		}
		if err := CapReadable(ctx, d.Store, id); err != nil {
			return nil, true, err
		}
		var run *db.Run
		if err := d.read(func(q db.CoreConn) error {
			var err error
			run, err = db.ActiveRun(ctx, q, *to)
			return err
		}); err != nil {
			return nil, true, err
		}
		if run == nil || run.State != "running" {
			if run == nil || run.State != "starting" {
				failure, err := d.APIBots.NativeStart(ctx, *to)
				if err != nil {
					return nil, true, err
				}
				if failure != nil {
					return nil, true, d.exec(ctx, sqlFailPending, *failure, id)
				}
			}
			return nil, true, nil
		}
	}
	if existing != nil {
		return existing, false, nil
	}
	running, err := d.runningRun(ctx, *to)
	if err != nil {
		return nil, true, err
	}
	if !running {
		if werr := d.waitStuck(ctx, id, from, *to, "target bot not running"); werr != nil {
			return nil, false, werr
		}
		return nil, false, nil
	}
	if isAPI {
		var inflight bool
		if err := d.read(func(q db.CoreConn) error {
			var err error
			inflight, err = exists(ctx, q, sqlHasInflight, *to)
			return err
		}); err != nil {
			return nil, true, err
		}
		if inflight {
			return nil, false, nil
		}
		tid, perr := d.APIBots.NativePrompt(ctx, *to, text, key)
		if perr == nil {
			return &tid, false, nil
		}
		created, err := d.existingTurn(ctx, *to, key)
		if err != nil || created != nil {
			return nil, true, err
		}
		return nil, false, d.deliveryFailed(ctx, id, from, *to, attempts, false)
	}
	if d.Prompter == nil {
		return nil, true, errPrompterMissing
	}
	f := from
	out, perr := d.Prompter.PromptQueueIfBusy(ctx, *to, text, key, files, RelaySrc{From: &f, Auth: relayAuth})
	if perr == nil {
		tid := string(out.TurnID)
		return &tid, false, nil
	}
	if errors.Is(perr, ErrNotWired) {
		return nil, true, perr
	}
	var lc *ports.LcError
	if errors.As(perr, &lc) && lc.Kind == ports.LcConflict {
		if cluster != nil && d.Clusters != nil {
			d.Clusters.SkipRefused(id, *to)
		}
		reason := "delivery conflict"
		if lc.Message != "" {
			reason = "delivery conflict: " + lc.Message
		}
		if werr := d.waitStuck(ctx, id, from, *to, reason); werr != nil {
			return nil, false, werr
		}
		return nil, false, nil
	}
	created, err := d.existingTurn(ctx, *to, key)
	if err != nil || created != nil {
		return nil, true, err
	}
	return nil, false, d.deliveryFailed(ctx, id, from, *to, attempts, permanentLc(perr))
}

func (d *Deps) notifyResult(ctx context.Context, id, from, to string, turn *string, state string, attempts int64, failure *string) error {
	toConv, err := db.EnsureConversationID(ctx, d.Store, to)
	if err != nil {
		return err
	}
	if turn != nil && state != "failed" {
		effTurn, deferred, derr := d.runningNoticeDeferral(ctx, id, from, to, turn)
		if derr != nil {
			return derr
		}
		if deferred {
			return nil
		}
		turn = effTurn
	}
	var unabsorbed, mixed bool
	if turn != nil {
		if err := d.read(func(q db.CoreConn) error {
			var err error
			if unabsorbed, err = exists(ctx, q, sqlInsertUnabsorbed, to, toConv, *turn, db.IsoIn(-insertAbsorbWaitSecs)); err != nil || unabsorbed {
				return err
			}
			mixed, err = exists(ctx, q, db.MixedTurnInputSQL, *turn)
			return err
		}); err != nil || unabsorbed {
			return err
		}
	}
	var parts []string
	var supplemented bool
	if turn != nil {
		if parts, supplemented, err = lcaux.SupplementedReplies(ctx, d.Store, *turn); err != nil {
			return err
		}
	}
	var status string
	var reply *string
	switch {
	case state == "failed":
		status = "denied"
	case turn != nil:
		var st string
		var r sql.NullString
		var found bool
		if err := d.read(func(q db.CoreConn) error {
			var err error
			found, err = scanOne(ctx, q, fill(sqlResultTmpl, db.TurnReplyContentSQL("t.id")), []any{*turn}, &st, &r)
			return err
		}); err != nil || !found {
			return err
		}
		status, reply = st, ns(r)
	case state == "answered":
		status = "unavailable"
	default:
		return nil
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, from)
	if err != nil {
		return err
	}
	noticeKey := fmt.Sprintf("relay-result:%s:r%d", id, attempts)
	var linkN sql.NullString
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err := scanOne(ctx, q, sqlNoticeLink, []any{id}, &linkN)
		if err != nil || !found {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	if linkN.Valid && linkN.String != "" {
		done, err := d.mergedLinkOutcome(ctx, id, linkN.String, to, turn, supplemented, attempts, from)
		if done {
			return err
		}
		if err != nil {
			return err
		}
	}
	var prevID, prevStatus, prevDelivery string
	var prevVerified int64
	var hasPrev bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		hasPrev, err = scanOne(ctx, q, sqlPreviousNotice, []any{conv, noticeKey}, &prevID, &prevStatus, &prevDelivery, &prevVerified)
		return err
	}); err != nil {
		return err
	}
	if hasPrev {
		if err := d.exec(ctx, sqlSetNoticeTurn, prevID, id); err != nil {
			return err
		}
		if prevDelivery == "ok" && prevVerified == 1 && prevStatus != "queued" {
			return d.markResultNotified(ctx, id, to, turn, supplemented)
		}
		if prevStatus == "queued" || (prevStatus == "in_flight" && prevDelivery != "failed") {
			return nil
		}
		if prevDelivery != "failed" {
			if err := d.alert(ctx, "relay_result_delivery_unknown", "relay_result_undeliverable:", id, from, to); err != nil {
				return err
			}
			return d.exec(ctx, sqlFailUnconfirmed, db.Now(), id)
		}
		return d.exec(ctx, sqlClearLinkAttempt, fmt.Sprintf("notification %s/%s", prevStatus, prevDelivery), id, attempts)
	}
	if attempts >= 4 {
		if err := d.alert(ctx, "relay_result_undeliverable", "relay_result_undeliverable:", id, from, to); err != nil {
			return err
		}
		return d.exec(ctx, sqlFailRetryLimit, db.Now(), id)
	}
	if perr := d.allowed(ctx, from, to, AdmitResultNotice); perr != nil {
		kind, reason := classify(perr)
		if kind == DenyUnavailable {
			return errors.New(reason)
		}
		if err := d.alert(ctx, "relay_result_undeliverable", "relay_result_undeliverable:", id, from, to); err != nil {
			return err
		}
		return d.exec(ctx, sqlFailDenied, reason, db.Now(), id)
	}
	if running, err := d.runningRun(ctx, from); err != nil || !running {
		return err
	}
	var kind string
	if err := d.read(func(q db.CoreConn) error {
		return scanRequired(ctx, q, sqlBotKind, []any{from}, &kind)
	}); err != nil {
		return err
	}
	var qID, qCRID string
	var qText sql.NullString
	foundQ := false
	if err := d.read(func(q db.CoreConn) error {
		var err error
		foundQ, err = scanOne(ctx, q, sqlQueuedNotice, []any{conv}, &qID, &qCRID, &qText)
		return err
	}); err != nil {
		return err
	}
	if foundQ {
		creatorID, isResult := parseFirstNoticeKey(qCRID)
		if !isResult || creatorID == id {
			return nil
		}
		var namePtr *string
		if err := d.read(func(q db.CoreConn) error {
			var err error
			namePtr, err = optString(ctx, q, sqlBotName, to)
			return err
		}); err != nil {
			return err
		}
		if namePtr == nil {
			namePtr = &to
		}
		answer := composeResultAnswer(id, status, failure, reply, mixed, supplemented, parts, turn, kind)
		b := mergedSection{
			text:   fmt.Sprintf("request_id=%s 目標=%s 狀態=%s\n%s", id, *namePtr, status, answer),
			failed: isFailedStatus(status),
			tail:   status != "denied" && status != "unavailable",
		}
		if err := d.mergeResultNotice(ctx, qID, qCRID, ns(qText), b, id, creatorID, from); err != nil {
			if errors.Is(err, errMergeLostRace) {
				return nil
			}
			return err
		}
		return nil
	}
	text := composeResult(id, status, failure, reply, mixed, supplemented, parts, turn, kind)
	if d.Prompter == nil {
		return errPrompterMissing
	}
	t := to
	_, perr := d.Prompter.PromptQueueIfBusy(ctx, from, text, noticeKey, nil, RelaySrc{From: &t, DaemonNotice: true})
	if perr == nil || errors.Is(perr, ErrNotWired) {
		return perr
	}
	slog.Warn("relay result notice not accepted", "request", id)
	var hasTurn bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		hasTurn, err = exists(ctx, q, sqlNoticeExists, conv, noticeKey)
		return err
	}); err != nil || hasTurn {
		return err
	}
	var lc *ports.LcError
	if errors.As(perr, &lc) && lc.Kind == ports.LcConflict {
		if sent, ok := lc.Body["sent"].(bool); ok && !sent {
			return d.exec(ctx, sqlNoticeAttempt, "notification temporarily unavailable", id, attempts)
		}
	}
	if err := d.alert(ctx, "relay_result_delivery_unknown", "relay_result_undeliverable:", id, from, to); err != nil {
		return err
	}
	return d.exec(ctx, sqlFailNoticeUnknown, "notification delivery unconfirmed", db.Now(), id)
}

func composeResultAnswer(id, status string, failure, reply *string, mixed, supplemented bool, parts []string, turn *string, kind string) string {
	var answer string
	switch {
	case status == "denied":
		why := "目前的授權或參與者狀態不允許"
		if failure != nil {
			why = *failure
		}
		answer = fmt.Sprintf("請求未投遞：%s。", why)
	case status == "unavailable":
		answer = "目標回合紀錄已不存在，無法確認回覆內容。"
	case status == "unconfirmed":
		answer = "送出未確認；請檢查目標輸入框，勿盲目重送。"
	case status == "failed":
		answer = "目標回合失敗；沒有可確認的完整回覆。"
	case mixed:
		answer = "目標回合混入其他輸入，無法可靠歸屬回覆；請查看該回合。"
	case reply != nil && strings.TrimSpace(*reply) != "":
		limit := lcaux.NoticeReplyLimit(kind)
		note, excerpt := "", clipResult(*reply, limit, id)
		if supplemented {
			target := "-"
			if turn != nil {
				target = *turn
			}
			note = fmt.Sprintf("%s以下依序是這一回合的每一段回覆，後面的段落可能是在回答補充。完整內容在目標回合 %s。\n", noticeSupplementedPrefix, target)
			excerpt = lcaux.JoinResultReplies(parts, limit, id)
		}
		fence := lcaux.FenceFor(excerpt)
		preface := noticePrefaceReplied
		if status == "completed_fallback" {
			preface = noticePrefaceFallback
		}
		answer = fmt.Sprintf("%s%s\n%s\n%stext\n%s\n%s", note, preface, noticeMarkerLine, fence, excerpt, fence)
	default:
		answer = "目標的這一回合已結束，但未擷取到回覆。"
	}
	return answer
}

func clipResult(reply string, limit int, id string) string {
	if n := utf8.RuneCountInString(reply); n > limit {
		return takeRunes(reply, limit) + lcaux.ResultClipHint(n, id, "")
	}
	return reply
}

func resultTail(status string) string {
	if status == "denied" || status == "unavailable" {
		return ""
	}
	return fmt.Sprintf("\n（第 1 則，最終：否——若目標之後自行接續回合，例如背景任務完成，會再以「後續」通知；直到目標開始新工作或 %d 分鐘後停止。）", FollowCfgFromEnv().WindowSec/60)
}

func composeResult(id, status string, failure, reply *string, mixed, supplemented bool, parts []string, turn *string, kind string) string {
	answer := composeResultAnswer(id, status, failure, reply, mixed, supplemented, parts, turn, kind)
	return fmt.Sprintf("[daemon 請求結果通知，不是新請求] request_id=%s\n%s%s\n\n%s", id, answer, resultTail(status), lcaux.NoticeEnd)
}

type mergedSection struct {
	text   string
	failed bool
	tail   bool
}

func isFailedStatus(status string) bool {
	return status == "denied" || status == "failed" || status == "unconfirmed"
}

func composeMerged(sections []mergedSection) string {
	ordered := make([]mergedSection, 0, len(sections))
	for _, s := range sections {
		if s.failed {
			ordered = append(ordered, s)
		}
	}
	tail := ""
	for _, s := range sections {
		if s.tail {
			tail = resultTail("completed")
			break
		}
	}
	for _, s := range sections {
		if !s.failed {
			ordered = append(ordered, s)
		}
	}
	parts := make([]string, len(ordered))
	for i, s := range ordered {
		parts[i] = s.text
	}
	return fmt.Sprintf("[daemon 請求結果通知，不是新請求] %d 筆結果\n%s%s\n\n%s", len(ordered), strings.Join(parts, "\n\n"), tail, lcaux.NoticeEnd)
}

func parseFirstNoticeKey(crid string) (string, bool) {
	rest, ok := strings.CutPrefix(crid, "relay-result:")
	if !ok || strings.Contains(rest, ":f:") {
		return "", false
	}
	idx := strings.LastIndex(rest, ":r")
	if idx <= 0 {
		return "", false
	}
	suffix := rest[idx+2:]
	if suffix == "" {
		return "", false
	}
	for _, c := range suffix {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return rest[:idx], true
}

func (d *Deps) memberSection(ctx context.Context, id string) (mergedSection, error) {
	var from, to, state string
	var turnN, errN sql.NullString
	if err := d.read(func(q db.CoreConn) error {
		return scanRequired(ctx, q, sqlMemberRow, []any{id}, &from, &to, &turnN, &state, &errN)
	}); err != nil {
		return mergedSection{}, err
	}
	var kind, name string
	if err := d.read(func(q db.CoreConn) error {
		if err := scanRequired(ctx, q, sqlBotKind, []any{from}, &kind); err != nil {
			return err
		}
		return scanRequired(ctx, q, sqlBotName, []any{to}, &name)
	}); err != nil {
		return mergedSection{}, err
	}
	status := ""
	var reply *string
	var failure *string
	var mixed, supplemented bool
	var parts []string
	var err error
	switch {
	case state == "failed":
		status = "denied"
		failure = ns(errN)
	case turnN.Valid:
		turn := turnN.String
		var st string
		var r sql.NullString
		if err := d.read(func(q db.CoreConn) error {
			return scanRequired(ctx, q, fill(sqlResultTmpl, db.TurnReplyContentSQL("t.id")), []any{turn}, &st, &r)
		}); err != nil {
			return mergedSection{}, err
		}
		status, reply = st, ns(r)
		if err := d.read(func(q db.CoreConn) error {
			var err error
			mixed, err = exists(ctx, q, db.MixedTurnInputSQL, turn)
			return err
		}); err != nil {
			return mergedSection{}, err
		}
		if parts, supplemented, err = lcaux.SupplementedReplies(ctx, d.Store, turn); err != nil {
			return mergedSection{}, err
		}
	default:
		status = "unavailable"
	}
	var turnPtr *string
	if turnN.Valid {
		turnPtr = &turnN.String
	}
	answer := composeResultAnswer(id, status, failure, reply, mixed, supplemented, parts, turnPtr, kind)
	return mergedSection{
		text:   fmt.Sprintf("request_id=%s 目標=%s 狀態=%s\n%s", id, name, status, answer),
		failed: isFailedStatus(status),
		tail:   status != "denied" && status != "unavailable",
	}, nil
}

var errMergeLostRace = errors.New("relay result merge lost the claim race")

func (d *Deps) mergeResultNotice(ctx context.Context, turnID, crid string, oldText *string, b mergedSection, bID, creatorID, recipient string) error {
	var members []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		members, err = strings1(ctx, q, sqlMergedMembers, turnID)
		return err
	}); err != nil {
		return err
	}
	seen := map[string]bool{creatorID: true, bID: true}
	order := []string{creatorID}
	for _, m := range members {
		if !seen[m] {
			seen[m] = true
			order = append(order, m)
		}
	}
	order = append(order, bID)
	if len(order) > 6 {
		return nil
	}
	sections := make([]mergedSection, 0, len(order))
	for _, id := range order {
		if id == bID {
			sections = append(sections, b)
			continue
		}
		s, err := d.memberSection(ctx, id)
		if err != nil {
			return err
		}
		sections = append(sections, s)
	}
	text := composeMerged(sections)
	if len(text) > 12*1024 {
		return nil
	}
	err := d.write(ctx, func(q db.CoreConn) error {
		n, err := execN(ctx, q, sqlMergePromptText, text, turnID, crid, oldText)
		if err != nil {
			return err
		}
		if n != 1 {
			return errMergeLostRace
		}
		if _, err := q.ExecContext(ctx, sqlMergeMessage, text, turnID); err != nil {
			return err
		}
		n, err = execN(ctx, q, sqlSetNoticeLink, turnID, bID)
		if err != nil {
			return err
		}
		if n != 1 {
			return errMergeLostRace
		}
		_, err = q.ExecContext(ctx, sqlSetNoticeLink, turnID, creatorID)
		return err
	})
	if err == nil && d.Emit != nil {
		d.emitMergedNotice(ctx, turnID, recipient)
	}
	return err
}

func (d *Deps) mergedLinkOutcome(ctx context.Context, id, link, to string, turn *string, supplemented bool, attempts int64, from string) (bool, error) {
	var status, delivery string
	var verified int64
	found := true
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, sqlMergedTurnState, []any{link}, &status, &delivery, &verified)
		return err
	}); err != nil {
		return true, err
	}
	if !found {
		return false, d.exec(ctx, sqlClearNoticeLink, id, link)
	}
	if delivery == "ok" && verified == 1 && status != "queued" {
		return true, d.markResultNotified(ctx, id, to, turn, supplemented)
	}
	if status == "queued" || status == "in_flight" && delivery != "failed" {
		return true, nil
	}
	if delivery != "failed" {
		if err := d.alert(ctx, "relay_result_delivery_unknown", "relay_result_undeliverable:", id, from, to); err != nil {
			return true, err
		}
		return true, d.exec(ctx, sqlFailUnconfirmed, db.Now(), id)
	}
	return true, d.exec(ctx, sqlClearLinkRetry, fmt.Sprintf("notification %s/%s", status, delivery), id, attempts, link)
}
