package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	DeputyMinAfterSec     uint32 = 60
	DeputyDefaultAfterSec uint32 = 180
	redirectPerSweep             = 1
	digestMax                    = 10
	DigestPrefix                 = "relay-deputy-digest:"
)

const (
	sqlRedirectedOpen = "SELECT EXISTS(SELECT 1 FROM relay_requests WHERE from_bot_id=? AND to_bot_id=? AND redirected_from IS NOT NULL AND state IN ('pending','delivered'))"
	sqlActing         = "SELECT EXISTS(SELECT 1 FROM relay_requests r JOIN bots b ON b.id=r.to_bot_id JOIN projects p ON p.id=b.project_id WHERE r.to_bot_id=? AND p.deputy_bot_id=b.id AND p.mode='expert' AND p.deleted_at IS NULL AND r.redirected_from IS NOT NULL AND r.state IN ('pending','delivered'))"
	sqlRunStatus      = "SELECT state,agent_status FROM runs WHERE bot_id=? AND state IN ('starting','running','stopping')"
	sqlDeputyProjects = "SELECT id,deputy_bot_id,deputy_after_sec FROM projects WHERE deleted_at IS NULL AND handed_off_to IS NULL AND mode='expert' AND deputy_bot_id IS NOT NULL"
	sqlDigestManagers = "SELECT DISTINCT redirected_from FROM relay_requests WHERE redirected_from IS NOT NULL AND digest_at IS NULL AND state IN ('answered','notified','failed')"
	sqlProjectManager = "SELECT id,name FROM bots WHERE project_id=? AND role='manager' AND managed_by='user' AND parent_bot_id IS NULL AND deleted_at IS NULL LIMIT 1"
	sqlDeputyOK       = "SELECT EXISTS(SELECT 1 FROM bots WHERE id=? AND project_id=? AND parent_bot_id IS NULL AND deleted_at IS NULL AND role IN ('advisor','specialist') AND manager_use=1)"
	sqlDeputyBusy     = "SELECT EXISTS(SELECT 1 FROM relay_requests WHERE to_bot_id=? AND redirected_from IS NOT NULL AND state IN ('pending','delivered'))"
	sqlRedirectCands  = "SELECT id, prompt_text FROM relay_requests WHERE to_bot_id=? AND state='pending' AND to_turn_id IS NULL AND redirected_from IS NULL AND from_bot_id<>? AND julianday(created_at)<=julianday('now')-?/86400.0 ORDER BY created_at LIMIT ?"
	sqlBotProject     = "SELECT project_id FROM bots WHERE id=?"
	sqlRedirectMove   = "UPDATE OR IGNORE relay_requests SET to_bot_id=?,redirected_from=?,redirected_at=?,attempts=0,error=NULL WHERE id=? AND state='pending' AND to_turn_id IS NULL AND to_bot_id=? AND redirected_from IS NULL AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.client_request_id='relay-request:'||relay_requests.id)"
	sqlDigestRowsTmpl = "SELECT r.id,(SELECT name FROM bots WHERE id=r.from_bot_id),r.prompt_text,r.state,r.error,{} FROM relay_requests r WHERE r.redirected_from=? AND r.digest_at IS NULL AND r.state IN ('answered','notified','failed') ORDER BY r.created_at LIMIT ?"
	sqlRequestTarget  = "SELECT to_bot_id FROM relay_requests WHERE id=?"
	sqlMarkDigested   = "UPDATE relay_requests SET digest_at=? WHERE id=? AND digest_at IS NULL"
	sqlBotBasics      = "SELECT id,name,project_id,parent_bot_id,deleted_at,role,manager_use FROM bots WHERE id=?"
)

type DeputyCfg struct {
	BotID    string
	AfterSec uint32
}

func badValue(body map[string]any) error {
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

func asU64(v any) (uint64, bool) {
	switch n := v.(type) {
	case json.Number:
		u, err := strconv.ParseUint(n.String(), 10, 64)
		return u, err == nil
	case uint64:
		return n, true
	case uint32:
		return uint64(n), true
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	default:
		return 0, false
	}
}

func ParsePatch(raw any) (*DeputyCfg, error) {
	bad := func(reason string) error { return badValue(map[string]any{"error": "bad_request", "reason": reason}) }
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case map[string]any:
		s, _ := v["bot_id"].(string)
		botID := strings.TrimSpace(s)
		if botID == "" {
			return nil, bad("deputy_bot_id_required")
		}
		after := DeputyDefaultAfterSec
		if a, ok := v["after_sec"]; ok && a != nil {
			n, ok := asU64(a)
			if !ok {
				return nil, bad("deputy_after_sec_invalid")
			}
			if n < uint64(DeputyMinAfterSec) {
				return nil, badValue(map[string]any{"error": "bad_request", "reason": "deputy_after_sec_too_small", "min": DeputyMinAfterSec})
			}
			if n > math.MaxUint32 {
				return nil, bad("deputy_after_sec_invalid")
			}
			after = uint32(n)
		}
		return &DeputyCfg{BotID: botID, AfterSec: after}, nil
	default:
		return nil, bad("deputy_invalid")
	}
}

type botBasics struct {
	ID         string
	Name       string
	ProjectID  string
	Parent     *string
	DeletedAt  *string
	Role       *string
	ManagerUse int64
}

func loadBot(ctx context.Context, q db.CoreConn, id string) (*botBasics, error) {
	var b botBasics
	var parent, deleted, role sql.NullString
	found, err := scanOne(ctx, q, sqlBotBasics, []any{id}, &b.ID, &b.Name, &b.ProjectID, &parent, &deleted, &role, &b.ManagerUse)
	if err != nil || !found {
		return nil, err
	}
	b.Parent, b.DeletedAt, b.Role = ns(parent), ns(deleted), ns(role)
	return &b, nil
}

func ns(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func (d *Deps) ValidateTarget(ctx context.Context, projectID string, expert bool, cfg DeputyCfg) error {
	bad := func(reason string) error {
		return badValue(map[string]any{"error": "bad_request", "reason": reason, "bot_id": cfg.BotID})
	}
	if !expert {
		return bad("deputy_requires_expert_project")
	}
	if err := d.ready(); err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	var b *botBasics
	if err := d.read(func(q db.CoreConn) error {
		var err error
		b, err = loadBot(ctx, q, cfg.BotID)
		return err
	}); err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	if b == nil || b.DeletedAt != nil || b.ProjectID != projectID || b.Parent != nil {
		return bad("deputy_bot_not_found")
	}
	if b.Role == nil || (*b.Role != "advisor" && *b.Role != "specialist") {
		return bad("deputy_role_invalid")
	}
	return nil
}

func (d *Deps) RedirectedOpen(ctx context.Context, from, to string) (bool, error) {
	if err := d.ready(); err != nil {
		return false, err
	}
	var ok bool
	err := d.read(func(q db.CoreConn) error {
		var err error
		ok, err = exists(ctx, q, sqlRedirectedOpen, from, to)
		return err
	})
	return ok, err
}

func (d *Deps) Acting(ctx context.Context, botID string) bool {
	if d.ready() != nil {
		return false
	}
	var ok bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		ok, err = exists(ctx, q, sqlActing, botID)
		return err
	}); err != nil {
		return false
	}
	return ok
}

func (d *Deps) Decorate(ctx context.Context, text string, redirectedFrom *string) string {
	if redirectedFrom == nil {
		return text
	}
	name := *redirectedFrom
	if d.ready() == nil {
		_ = d.read(func(q db.CoreConn) error {
			b, err := loadBot(ctx, q, *redirectedFrom)
			if err == nil && b != nil {
				name = b.Name
			}
			return nil
		})
	}
	return fmt.Sprintf("[原本送給管理者 %s，他回合中太久，改由你（副管理者）代為處理：能回就直接回；需要管理者決策的請明說「留給管理者」，不要自己拍板。你處理過的事會在他閒下來時以摘要回報給他。]\n\n%s", name, text)
}

func runStatus(ctx context.Context, q db.CoreConn, botID string) (state, status string, ok bool) {
	found, err := scanOne(ctx, q, sqlRunStatus, []any{botID}, &state, &status)
	return state, status, err == nil && found
}

func (d *Deps) runIs(ctx context.Context, botID, state, status string) bool {
	var got bool
	_ = d.read(func(q db.CoreConn) error {
		s, a, ok := runStatus(ctx, q, botID)
		got = ok && s == state && a == status
		return nil
	})
	return got
}

func clampAfter(n *int64) uint32 {
	if n == nil {
		return DeputyDefaultAfterSec
	}
	v := *n
	if v < int64(DeputyMinAfterSec) {
		v = int64(DeputyMinAfterSec)
	}
	if v > math.MaxUint32 {
		v = math.MaxUint32
	}
	return uint32(v)
}

func (d *Deps) DeputySweep(ctx context.Context) {
	if err := d.ready(); err != nil {
		slog.Warn("relay deputy sweep failed", "error", err)
		return
	}
	type proj struct {
		id, deputy string
		after      *int64
	}
	var rows []proj
	if err := d.read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(ctx, sqlDeputyProjects)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var p proj
			var after sql.NullInt64
			if err := rs.Scan(db.StrictDests(&p.id, &p.deputy, &after)...); err != nil {
				return err
			}
			if after.Valid {
				v := after.Int64
				p.after = &v
			}
			rows = append(rows, p)
		}
		return rs.Err()
	}); err != nil {
		slog.Warn("relay deputy sweep failed", "error", err)
		return
	}
	for _, p := range rows {
		if err := d.sweepProject(ctx, p.id, p.deputy, clampAfter(p.after)); err != nil {
			slog.Warn("relay deputy sweep failed", "project", p.id, "error", err)
		}
	}
	var managers []string
	_ = d.read(func(q db.CoreConn) error {
		managers, _ = strings1(ctx, q, sqlDigestManagers)
		return nil
	})
	for _, m := range managers {
		if !d.runIs(ctx, m, "running", "idle") {
			continue
		}
		if err := d.digest(ctx, m); err != nil {
			slog.Warn("relay deputy digest failed", "manager", m, "error", err)
		}
	}
}

func (d *Deps) sweepProject(ctx context.Context, projectID, deputyID string, after uint32) error {
	var manager string
	var deputyOK bool
	if err := d.read(func(q db.CoreConn) error {
		var name string
		found, err := scanOne(ctx, q, sqlProjectManager, []any{projectID}, &manager, &name)
		if err != nil || !found {
			manager = ""
			return err
		}
		deputyOK, err = exists(ctx, q, sqlDeputyOK, deputyID, projectID)
		return err
	}); err != nil {
		return err
	}
	if manager == "" || !deputyOK {
		return nil
	}
	if d.runIs(ctx, manager, "running", "working") && d.runIs(ctx, deputyID, "running", "idle") {
		return d.redirect(ctx, manager, deputyID, after)
	}
	return nil
}

func (d *Deps) redirect(ctx context.Context, managerID, deputyID string, after uint32) error {
	type cand struct{ id, prompt string }
	var busy bool
	var cands []cand
	var projectID *string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		if busy, err = exists(ctx, q, sqlDeputyBusy, deputyID); err != nil || busy {
			return err
		}
		rs, err := q.QueryContext(ctx, sqlRedirectCands, managerID, deputyID, int64(after), int64(redirectPerSweep))
		if err != nil {
			return err
		}
		for rs.Next() {
			var c cand
			if err := rs.Scan(db.StrictDests(&c.id, &c.prompt)...); err != nil {
				rs.Close()
				return err
			}
			cands = append(cands, c)
		}
		if err := rs.Err(); err != nil {
			return err
		}
		if err := rs.Close(); err != nil {
			return err
		}
		projectID, err = optString(ctx, q, sqlBotProject, managerID)
		return err
	}); err != nil {
		return err
	}
	if busy {
		return nil
	}
	for _, c := range cands {
		unlock, ok := d.Locks.TryLock("relay-request:" + c.id)
		if !ok {
			continue
		}
		var moved int64
		err := d.write(ctx, func(q db.CoreConn) error {
			prior, err := optString(ctx, q, "SELECT error FROM relay_requests WHERE id=?", c.id)
			if err != nil {
				return err
			}
			moved, err = execN(ctx, q, sqlRedirectMove, deputyID, managerID, db.Now(), c.id, managerID, managerID)
			if err != nil || moved != 1 || prior == nil || !strings.HasPrefix(*prior, capUnreadablePrefix) {
				return err
			}
			_, err = q.ExecContext(ctx, "UPDATE relay_requests SET error=? WHERE id=?", *prior, c.id)
			return err
		})
		unlock()
		if err != nil {
			return err
		}
		if moved != 1 {
			continue
		}
		slog.Info("relay request redirected to the deputy manager", "request", c.id, "manager", managerID, "deputy", deputyID)
		if projectID == nil {
			continue
		}
		lerr := errors.New("ledger not wired")
		if d.Ledger != nil {
			lerr = d.Ledger.RedirectToDeputy(ctx, *projectID, managerID, deputyID, c.id, c.prompt)
		}
		if lerr != nil {
			slog.Warn("ledger items could not follow the redirect", "request", c.id, "error", lerr)
		}
	}
	return nil
}

type DigestRow struct {
	ID    string
	From  *string
	Text  string
	State string
	Error *string
	Reply *string
}

func (d *Deps) digest(ctx context.Context, managerID string) error {
	var rows []DigestRow
	var sender string
	var projectID *string
	if err := d.read(func(q db.CoreConn) error {
		stmt := strings.Replace(sqlDigestRowsTmpl, "{}", db.TurnReplyContentSQL("r.to_turn_id"), 1)
		rs, err := q.QueryContext(ctx, stmt, managerID, int64(digestMax))
		if err != nil {
			return err
		}
		for rs.Next() {
			var r DigestRow
			var from, e, reply sql.NullString
			if err := rs.Scan(db.StrictDests(&r.ID, &from, &r.Text, &r.State, &e, &reply)...); err != nil {
				rs.Close()
				return err
			}
			r.From, r.Error, r.Reply = ns(from), ns(e), ns(reply)
			rows = append(rows, r)
		}
		if err := rs.Err(); err != nil {
			return err
		}
		if err := rs.Close(); err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		found, err := scanOne(ctx, q, sqlRequestTarget, []any{rows[0].ID}, &sender)
		if err != nil {
			return err
		}
		if !found {
			return sql.ErrNoRows
		}
		projectID, err = optString(ctx, q, sqlBotProject, managerID)
		return err
	}); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	message := ComposeDigest(rows)
	crid := DigestPrefix + rows[0].ID
	if projectID != nil {
		var extra []string
		lerr := errors.New("ledger not wired")
		if d.Ledger != nil {
			extra, lerr = d.Ledger.DigestLines(ctx, *projectID, sender)
		}
		if lerr != nil {
			slog.Warn("ledger digest groups failed", "manager", managerID, "error", lerr)
			extra = nil
		}
		if len(extra) > 0 {
			message += "\n" + strings.Join(extra, "\n")
		}
	}
	if d.Turns == nil {
		slog.Warn("deputy digest could not be queued", "manager", managerID, "error", "turn ops not wired")
		return nil
	}
	s := sender
	_, err := d.Turns.PromptRelayedQueueable(ctx, ports.BotID(managerID), message, crid, &s, ports.QueueClassDaemonNotice)
	var lc *ports.LcError
	switch {
	case err == nil:
		now := db.Now()
		return d.write(ctx, func(q db.CoreConn) error {
			for _, r := range rows {
				if _, err := q.ExecContext(ctx, sqlMarkDigested, now, r.ID); err != nil {
					return err
				}
			}
			return nil
		})
	case errors.As(err, &lc) && lc.Kind == ports.LcConflict:
	default:
		slog.Warn("deputy digest could not be queued", "manager", managerID, "error", err)
	}
	return nil
}

func (d *Deps) MayRestart(ctx context.Context, caller, method string, parts []string, target db.Bot) bool {
	sub := ""
	if len(parts) > 3 {
		sub = parts[3]
	}
	restart := method == "POST" && len(parts) == 4 && (sub == "start" || sub == "restart")
	patch := method == "PATCH" && len(parts) == 3
	if !restart && !patch {
		return false
	}
	if target.ID == caller || target.DeletedAt != nil || target.ParentBotID != nil || target.ManagerUse == 0 || (target.Role != nil && *target.Role == "manager") {
		return false
	}
	if d.ready() != nil {
		return false
	}
	var me *botBasics
	if err := d.read(func(q db.CoreConn) error {
		var err error
		me, err = loadBot(ctx, q, caller)
		return err
	}); err != nil || me == nil {
		return false
	}
	return me.ProjectID == target.ProjectID && me.DeletedAt == nil && d.Acting(ctx, caller)
}

func clipLine(s string, n int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}

func ComposeDigest(rows []DigestRow) string {
	lines := []string{fmt.Sprintf("你回合中時，副管理者代你處理了 %d 件請求：", len(rows))}
	for i, r := range rows {
		var outcome string
		switch {
		case r.State == "failed":
			why := "未送達"
			if r.Error != nil {
				why = *r.Error
			}
			outcome = fmt.Sprintf("失敗（%s）", why)
		case r.Reply != nil && strings.TrimSpace(*r.Reply) != "":
			outcome = "回覆：" + clipLine(*r.Reply, 240)
		default:
			outcome = "已處理，沒有擷取到回覆文字"
		}
		from := "?"
		if r.From != nil {
			from = *r.From
		}
		lines = append(lines, fmt.Sprintf("%d. %s 問：%s → %s", i+1, from, clipLine(r.Text, 80), outcome))
	}
	lines = append(lines, "需要你決策的請自行接手；沒問題就不必回。")
	return strings.Join(lines, "\n")
}
