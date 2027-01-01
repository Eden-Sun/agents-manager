package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sweepParentsAtOnce     = 8
	fallbackSettleSecs     = 3
	childDoneRetryCooldown = 120
	WithdrawnWhy           = "使用者撤回了這則 daemon 自動通知：沒有送出，不會再送。"
)

type ActivityProbe interface {
	PaneStillBusy(ctx context.Context, runID string) bool
}

type BackgroundJobs interface {
	Known(runID string) (int, bool)
	Refresh(ctx context.Context, runID, kind string)
}

type working struct {
	mu  sync.Mutex
	set map[string]struct{}
}

func (w *working) start(turn string) (func(), bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.set == nil {
		w.set = map[string]struct{}{}
	}
	if _, ok := w.set[turn]; ok {
		return nil, false
	}
	w.set[turn] = struct{}{}
	return func() {
		w.mu.Lock()
		delete(w.set, turn)
		w.mu.Unlock()
	}, true
}

var errClockMissing = errors.New("child done: clock not wired")

func (d *Deps) OnCompletedTurn(ctx context.Context, turnID string) {
	if d.ready() != nil {
		return
	}
	done, ok := d.Locks.working.start(turnID)
	if !ok {
		return
	}
	go func() {
		defer gosafe.Recover("relay.Deps.OnCompletedTurn")
		defer done()
		if err := d.NotifyTurn(ctx, turnID); err != nil {
			slog.Warn("child done initial reconciliation failed", "turn", turnID, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(fallbackSettleSecs * time.Second):
		}
		if err := d.NotifyTurn(ctx, turnID); err != nil {
			slog.Warn("child done reconciliation failed; sweep will retry", "turn", turnID, "error", err)
		}
	}()
}

func (d *Deps) ChildDoneSweep(ctx context.Context) int {
	if err := d.ready(); err != nil {
		slog.Warn("child done sweep failed", "error", err)
		return 0
	}
	byParent := map[string][]string{}
	var order []string
	if err := d.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, cdSweepCandidates)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var turn, parent string
			if err := rows.Scan(db.StrictDests(&turn, &parent)...); err != nil {
				return err
			}
			if _, ok := byParent[parent]; !ok {
				order = append(order, parent)
			}
			byParent[parent] = append(byParent[parent], turn)
		}
		return rows.Err()
	}); err != nil {
		slog.Warn("child done sweep failed", "error", err)
		return 0
	}
	var mu sync.Mutex
	total := 0
	sem := make(chan struct{}, sweepParentsAtOnce)
	var wg sync.WaitGroup
	for _, parent := range order {
		turns := byParent[parent]
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer gosafe.Recover("relay.Deps.ChildDoneSweep")
			defer wg.Done()
			defer func() { <-sem }()
			n := 0
			for _, turn := range turns {
				if d.sweepTurn(ctx, turn) {
					n++
				}
			}
			mu.Lock()
			total += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	return total
}

func (d *Deps) sweepTurn(ctx context.Context, turn string) bool {
	done, ok := d.Locks.working.start(turn)
	if !ok {
		return false
	}
	defer done()
	if err := d.NotifyTurn(ctx, turn); err != nil {
		slog.Warn("child done reconciliation failed", "turn", turn, "error", err)
	}
	return true
}

type cdChildRow struct {
	ID, Name, Parent, Kind, RunID string
	StatusSince                   *string
	Gone                          bool
	Cwd                           *string
	LastStatus                    string
}

type cdStateRow struct {
	CoveredRowid       int64
	CoveredAt          *string
	PendingTurnID      *string
	PendingRowid       *int64
	PendingAt          *string
	PendingIdleAt      *string
	PendingBackground  *int64
	NotifiedBackground int64
	NotifiedAt         *string
	IdleAt             string
}

type sourceTurn struct {
	Rowid                             int64
	ID, CompletedAt, Status, Delivery string
	Reply                             *string
}

func ni(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (d *Deps) loadChild(ctx context.Context, turnID string) (*cdChildRow, error) {
	var c cdChildRow
	var since, cwd sql.NullString
	var gone int64
	var found bool
	err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, cdChild, []any{turnID, turnID}, &c.ID, &c.Name, &c.Parent, &c.Kind, &c.RunID, &since, &gone, &cwd, &c.LastStatus)
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	c.StatusSince, c.Cwd, c.Gone = ns(since), ns(cwd), gone != 0
	return &c, nil
}

func (d *Deps) boolQ(ctx context.Context, stmt string, args ...any) (bool, error) {
	var ok bool
	err := d.read(func(q db.CoreConn) error {
		var err error
		ok, err = exists(ctx, q, stmt, args...)
		return err
	})
	return ok, err
}

func (d *Deps) childStillActive(ctx context.Context, runID string) bool {
	var state, status string
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanOne(ctx, q, "SELECT state, agent_status FROM runs WHERE id = ?", []any{runID}, &state, &status)
		return err
	}); err != nil || !found || state != "running" {
		return false
	}
	if status == "working" || status == "blocked" {
		return true
	}
	if d.Activity == nil {
		return false
	}
	return d.Activity.PaneStillBusy(ctx, runID)
}

func (d *Deps) backgroundWorkRunning(ctx context.Context, runID, kind string) bool {
	if d.Background == nil {
		return false
	}
	if n, ok := d.Background.Known(runID); ok {
		return n > 0
	}
	d.Background.Refresh(ctx, runID, kind)
	n, ok := d.Background.Known(runID)
	return ok && n > 0
}

func (d *Deps) coverDeliveredRelay(ctx context.Context, c *cdChildRow, background bool) error {
	return d.write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, cdCoverRelayTarget, c.ID, c.Parent, c.ID); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, cdCoverRelayNotice, c.ID, c.ID, c.Parent); err != nil {
			return err
		}
		now := db.Now()
		_, err := q.ExecContext(ctx, cdCoverState, c.ID, c.ID, nullable(c.StatusSince), now, now, b2i(background), c.ID, c.ID, c.Parent, c.ID, c.ID, c.Parent, c.ID)
		return err
	})
}

func (d *Deps) NotifyTurn(ctx context.Context, turnID string) error {
	if err := d.ready(); err != nil {
		return err
	}
	c, err := d.loadChild(ctx, turnID)
	if err != nil || c == nil {
		return err
	}
	initAt := db.Now()
	if c.StatusSince != nil {
		initAt = *c.StatusSince
	}
	if err := d.exec(ctx, cdInitState, c.ID, initAt, turnID, db.Now()); err != nil {
		return err
	}
	noticeOnly, err := d.boolQ(ctx, cdNoticeOnly, c.ID, c.ID, c.ID, c.ID)
	if err != nil {
		return err
	}
	if !c.Gone && d.childStillActive(ctx, c.RunID) {
		return d.exec(ctx, cdSetActive, c.ID)
	}
	inflight, err := d.boolQ(ctx, cdRunInflight, c.RunID)
	if err != nil {
		return err
	}
	if inflight && !c.Gone {
		return d.exec(ctx, cdSetActive, c.ID)
	}
	background := !c.Gone && d.backgroundWorkRunning(ctx, c.RunID, c.Kind)
	unlock, err := d.Locks.Lock(ctx, c.Parent)
	if err != nil {
		return err
	}
	defer unlock()
	idle, err := d.boolQ(ctx, cdIdle, c.RunID)
	if err != nil {
		return err
	}
	if !idle && !c.Gone {
		return nil
	}
	if err := d.coverDeliveredRelay(ctx, c, background); err != nil {
		return err
	}
	if noticeOnly && !c.Gone {
		if owed, err := d.backgroundNoticeOwed(ctx, c.ID, background); err != nil || !owed {
			return err
		}
	}
	return d.notifyLocked(ctx, c, background)
}

func (d *Deps) sourceTurns(ctx context.Context, c *cdChildRow) ([]sourceTurn, error) {
	var out []sourceTurn
	err := d.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, fill(cdSourceTurnsTmpl, db.TurnReplyContentSQL("t.id")), c.ID, c.Parent, c.Parent)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t sourceTurn
			var reply sql.NullString
			if err := rows.Scan(db.StrictDests(&t.Rowid, &t.ID, &t.CompletedAt, &t.Status, &t.Delivery, &reply)...); err != nil {
				return err
			}
			t.Reply = ns(reply)
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

func (d *Deps) loadState(ctx context.Context, child string) (cdStateRow, error) {
	var s cdStateRow
	var covAt, pTurn, pAt, pIdle, nAt sql.NullString
	var pRow, pBg sql.NullInt64
	err := d.read(func(q db.CoreConn) error {
		return scanRequired(ctx, q, cdState, []any{child}, &s.CoveredRowid, &covAt, &pTurn, &pRow, &pAt, &pIdle, &pBg, &s.NotifiedBackground, &nAt, &s.IdleAt)
	})
	s.CoveredAt, s.PendingTurnID, s.PendingAt, s.PendingIdleAt, s.NotifiedAt = ns(covAt), ns(pTurn), ns(pAt), ns(pIdle), ns(nAt)
	s.PendingRowid, s.PendingBackground = ni(pRow), ni(pBg)
	return s, err
}

func (d *Deps) backgroundNoticeOwed(ctx context.Context, child string, background bool) (bool, error) {
	st, err := d.loadState(ctx, child)
	return err == nil && st.NotifiedBackground != 0 && !background, err
}

func (d *Deps) txExec(ctx context.Context, stmts ...[]any) error {
	return d.write(ctx, func(q db.CoreConn) error {
		for _, s := range stmts {
			if _, err := q.ExecContext(ctx, s[0].(string), s[1:]...); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *Deps) staleBatch(ctx context.Context, c *cdChildRow, st cdStateRow, background bool) (bool, error) {
	newSources, err := d.boolQ(ctx, cdNewSources, c.ID)
	if err != nil {
		return false, err
	}
	return newSources || (st.PendingIdleAt != nil && *st.PendingIdleAt < st.IdleAt) || (st.PendingBackground != nil && *st.PendingBackground == 1 && !background), nil
}

func (d *Deps) notifyLocked(ctx context.Context, c *cdChildRow, background bool) error {
	turns, err := d.sourceTurns(ctx, c)
	if err != nil {
		return err
	}
	hasPending, err := d.boolQ(ctx, cdHasPending, c.ID)
	if err != nil {
		return err
	}
	if len(turns) == 0 && !hasPending {
		latestIsNotice, err := d.boolQ(ctx, cdLatestIsNotice, c.ID, c.Parent)
		if err != nil {
			return err
		}
		if latestIsNotice && !c.Gone {
			if owed, err := d.backgroundNoticeOwed(ctx, c.ID, background); err != nil || !owed {
				return err
			}
		}
	}
	if len(turns) == 0 && (c.StatusSince != nil || hasPending || c.Gone) {
		at := db.Now()
		if c.StatusSince != nil {
			at = *c.StatusSince
		}
		turns = append(turns, sourceTurn{ID: c.RunID, CompletedAt: at, Status: "idle_without_turn", Delivery: "ok"})
	}
	if len(turns) == 0 {
		return nil
	}
	latest := turns[len(turns)-1]
	if err := d.write(ctx, func(q db.CoreConn) error {
		for _, t := range turns {
			if t.Status == "idle_without_turn" {
				continue
			}
			if _, err := q.ExecContext(ctx, cdAddSource, c.ID, t.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if !c.Gone && latest.Status == "completed_fallback" {
		if s, ok := secsSince(latest.CompletedAt, time.Now()); ok && s < fallbackSettleSecs {
			return nil
		}
	}
	pinged, err := d.boolQ(ctx, cdLatestIsPing, c.ID)
	if err != nil {
		return err
	}
	ss := nullable(c.StatusSince)
	if pinged {
		ss = nullable(nil)
	}
	if err := d.exec(ctx, cdSetIdle, latest.ID, ss, ss, ss, latest.CompletedAt, latest.ID, c.ID); err != nil {
		return err
	}
	st, err := d.loadState(ctx, c.ID)
	if err != nil {
		return err
	}
	conv, err := db.EnsureConversationID(ctx, d.Store, c.Parent)
	if err != nil {
		return err
	}
	prefix := lcaux.ChildDoneCRIDPrefix + c.ID + ":"
	if st.PendingTurnID != nil {
		base := *st.PendingTurnID
		var crid, status, delivery, at, deliveredAt string
		var withdrawn, verified int64
		var found bool
		if err := d.read(func(q db.CoreConn) error {
			var err error
			found, err = scanOne(ctx, q, cdLastNotice, []any{WithdrawnWhy, conv, base, base, base}, &crid, &status, &delivery, &at, &withdrawn, &deliveredAt, &verified)
			return err
		}); err != nil {
			return err
		}
		if found {
			switch {
			case delivery == "ok" && verified == 1 && status != "queued":
				if err := d.txExec(ctx, []any{cdCoverBatch, c.ID, base}, []any{cdDelivered, deliveredAt, c.ID}); err != nil {
					return err
				}
				st.NotifiedAt = &deliveredAt
				if st.PendingRowid != nil {
					st.CoveredRowid = *st.PendingRowid
				}
				st.CoveredAt = st.PendingAt
				st.NotifiedBackground = 0
				if st.PendingBackground != nil {
					st.NotifiedBackground = *st.PendingBackground
				}
				st.PendingTurnID = nil
			case withdrawn != 0:
				stale, err := d.staleBatch(ctx, c, st, background)
				if err != nil || !stale {
					return err
				}
				return d.txExec(ctx, []any{cdCoverBatch, c.ID, base}, []any{cdClearPending, c.ID})
			case status == "queued" || (status == "in_flight" && delivery == "pending"):
				return nil
			default:
				attempt := lcaux.AttemptOf(base, crid)
				if attempt >= lcaux.ChildDoneRetryLimit {
					if err := lcaux.AlertUndeliverable(ctx, d.Inbox, c.Parent, c.Name, base, attempt); err != nil {
						return err
					}
					stale, err := d.staleBatch(ctx, c, st, background)
					if err != nil || !stale {
						return err
					}
					return d.txExec(ctx, []any{cdReleaseBatch, c.ID, base}, []any{cdClearPending, c.ID})
				}
				if s, ok := secsSince(at, time.Now()); !ok || s < childDoneRetryCooldown {
					return nil
				}
			}
		}
	}
	var parentRun *db.Run
	if err := d.read(func(q db.CoreConn) error {
		var err error
		parentRun, err = db.ActiveRun(ctx, q, c.Parent)
		return err
	}); err != nil || parentRun == nil {
		return err
	}
	var unassigned []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		unassigned, err = strings1(ctx, q, cdUnassigned, c.ID)
		return err
	}); err != nil {
		return err
	}
	goneBase := prefix + "gone:" + c.RunID
	goneDelivered := false
	if c.Gone {
		if goneDelivered, err = d.boolQ(ctx, cdGoneDelivered, conv, goneBase, goneBase, goneBase); err != nil {
			return err
		}
	}
	goneOwed := c.Gone && !goneDelivered
	backgroundFinished := st.NotifiedBackground != 0 && !background
	idleAgain := (st.NotifiedAt != nil && *st.NotifiedAt < st.IdleAt) || (st.NotifiedAt == nil && latest.Status == "idle_without_turn")
	if st.PendingTurnID == nil {
		if len(unassigned) == 0 && !backgroundFinished && !idleAgain && !goneOwed {
			return nil
		}
		if c.Gone && !goneOwed {
			return nil
		}
		latestUnassigned := latest
		for i := len(turns) - 1; i >= 0; i-- {
			if slices.Contains(unassigned, turns[i].ID) {
				latestUnassigned = turns[i]
				break
			}
		}
		var base string
		switch {
		case goneOwed:
			base = goneBase
		case len(unassigned) == 0:
			tag := "idle"
			if backgroundFinished {
				tag = "background"
			}
			base = prefix + latest.ID + ":" + tag + db.NewULID()
		default:
			base = prefix + latestUnassigned.ID
		}
		exists, err := d.boolQ(ctx, cdBaseExists, conv, base, base, base)
		if err != nil {
			return err
		}
		adoptLegacy := !c.Gone && exists && len(unassigned) == 1 && st.PendingIdleAt == nil && !background
		if exists && !adoptLegacy && !goneOwed {
			base += ":episode" + db.NewULID()
		}
		if err := d.txExec(ctx, []any{cdAssignBatch, base, c.ID}, []any{cdSetPending, base, latest.Rowid, latest.CompletedAt, st.IdleAt, b2i(background), c.ID}); err != nil {
			return err
		}
		if adoptLegacy {
			return nil
		}
		bg := b2i(background)
		rowid := latest.Rowid
		at := latest.CompletedAt
		st.PendingTurnID, st.PendingRowid, st.PendingAt, st.PendingBackground = &base, &rowid, &at, &bg
	}
	return d.sendChildNotice(ctx, c, st, turns, conv, prefix, background, backgroundFinished, idleAgain, goneOwed)
}

func (d *Deps) sendChildNotice(ctx context.Context, c *cdChildRow, st cdStateRow, turns []sourceTurn, conv, prefix string, background, backgroundFinished, idleAgain, goneOwed bool) error {
	base := *st.PendingTurnID
	var lastCRID *string
	var parentKind string
	var batch []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		if lastCRID, err = optString(ctx, q, cdLastCRID, conv, base, base, base); err != nil {
			return err
		}
		if err = scanRequired(ctx, q, cdBotKind, []any{c.Parent}, &parentKind); err != nil {
			return err
		}
		batch, err = strings1(ctx, q, cdBatchTurns, c.ID, base)
		return err
	}); err != nil {
		return err
	}
	crid := base
	if lastCRID != nil {
		crid = fmt.Sprintf("%s:r%d", base, lcaux.AttemptOf(base, *lastCRID)+1)
	}
	limit := lcaux.NoticeReplyLimit(parentKind)
	var excerpts []string
	if len(batch) == 0 && !c.Gone && st.PendingRowid != nil && *st.PendingRowid > 0 {
		excerpts = append(excerpts, fmt.Sprintf("來源回合紀錄已刪除，請讀 child 的 pane：herdr agent read %s --lines 200", c.Name))
	}
	unknownSent := false
	for _, t := range turns {
		if !slices.Contains(batch, t.ID) {
			continue
		}
		if t.Status == "failed" && t.Delivery == "unknown" {
			unknownSent = true
			excerpts = append(excerpts, fmt.Sprintf("回合 %s：送出未確認，請檢查輸入框：herdr agent read %s --lines 200", t.ID, c.Name))
			continue
		}
		if t.Status == "failed" {
			failedRelay, err := d.boolQ(ctx, cdFailedRelay, c.Parent, c.ID, t.ID, t.ID)
			if err != nil {
				return err
			}
			if failedRelay {
				excerpts = append(excerpts, fmt.Sprintf("回合 %s：失敗，沒有可確認的完整回覆。", t.ID))
				continue
			}
		}
		switch {
		case t.Reply != nil && strings.TrimSpace(*t.Reply) != "":
			reported, err := lcaux.ChildAlreadyReported(ctx, d.Store, conv, c.ID, prefix, t.ID, *t.Reply)
			if err != nil {
				return err
			}
			if reported {
				continue
			}
			parts, supplemented, err := lcaux.SupplementedReplies(ctx, d.Store, t.ID)
			if err != nil {
				return err
			}
			if supplemented && len(parts) > 0 {
				head := fmt.Sprintf("回合 %s（中間有使用者補充，以下依序是這一回合的每一段回覆，後面的段落可能是在回答補充）：\n", t.ID)
				budget := max(limit-utf8.RuneCountInString(head), 0)
				excerpts = append(excerpts, head+lcaux.JoinReplies(parts, budget))
			} else {
				excerpts = append(excerpts, fmt.Sprintf("回合 %s：\n%s", t.ID, *t.Reply))
			}
		case c.Gone:
			excerpts = append(excerpts, fmt.Sprintf("回合 %s：沒有回覆文字；child pane 已收掉。", t.ID))
		default:
			excerpts = append(excerpts, fmt.Sprintf("回合 %s：未擷取到回覆（沒有回覆文字），請讀它的 pane：herdr agent read %s --lines 200", t.ID, c.Name))
		}
	}
	pendingBg := st.PendingBackground != nil && *st.PendingBackground == 1
	if len(excerpts) == 0 && !backgroundFinished && !idleAgain && !goneOwed && !pendingBg {
		return d.txExec(ctx, []any{cdCoverBatch, c.ID, base}, []any{cdSettleEmpty, db.Now(), c.ID})
	}
	n := len(excerpts)
	slices.Reverse(excerpts)
	if n > 1 {
		excerpts = append([]string{fmt.Sprintf("本次合併 %d 個回合（最新回合在前；完整內容可讀 child 的對話或 pane）。", n)}, excerpts...)
	}
	if len(excerpts) == 0 {
		switch {
		case c.Gone:
			excerpts = append(excerpts, "child pane 已收掉，沒有新的回覆文字。")
		case backgroundFinished:
			excerpts = append(excerpts, "背景工作已結束，child 仍閒置。")
		default:
			excerpts = append(excerpts, "未擷取到回覆，child 已閒置，請讀它的 pane。")
		}
	}
	message := lcaux.ChildDoneMessageForChild(c.ID, c.Name, strings.Join(excerpts, "\n\n"), limit)
	if unknownSent {
		message = strings.Replace(message, "已完成一個回合", "有回合送出未確認", 1)
	}
	if c.Gone {
		message = strings.Replace(message, "已完成一個回合。", "意外結束。", 1)
	}
	annotation := ""
	switch {
	case c.Gone:
		var lastTurn *string
		if err := d.read(func(q db.CoreConn) error {
			var err error
			lastTurn, err = optString(ctx, q, cdLastTurn, c.ID)
			return err
		}); err != nil {
			return err
		}
		lt, cwd := "未知", "未知"
		if lastTurn != nil {
			lt = *lastTurn
		}
		if c.Cwd != nil {
			cwd = *c.Cwd
		}
		annotation = fmt.Sprintf("child 意外結束（agent 不在）；最後狀態：%s；最後一回合 id：%s；worktree 路徑：%s。\n", c.LastStatus, lt, cwd)
	case pendingBg:
		annotation = "回合停了、背景工作仍在跑。\n"
	case backgroundFinished:
		annotation = "背景工作已結束，child 仍閒置。\n"
	}
	if annotation != "" {
		message = strings.Replace(message, "\n\n", "\n"+annotation+"\n", 1)
	}
	slotBusy, err := d.boolQ(ctx, cdSlotBusy, conv, crid)
	if err != nil || slotBusy {
		return err
	}
	if d.Turns == nil {
		return errors.New("child done: turn ops not wired")
	}
	child := c.ID
	_, perr := d.Turns.PromptRelayedQueueable(ctx, ports.BotID(c.Parent), message, crid, &child, ports.QueueClassDaemonNotice)
	if perr == nil || errors.Is(perr, ErrNotWired) {
		return perr
	}
	var lc *ports.LcError
	if !(errors.As(perr, &lc) && lc.Kind == ports.LcConflict && lcaux.UnsentComposerConflict(lc.Body)) {
		var run *db.Run
		if err := d.read(func(q db.CoreConn) error {
			var err error
			run, err = db.ActiveRun(ctx, q, c.Parent)
			return err
		}); err != nil {
			return err
		}
		if run != nil {
			slog.Warn("child notice attempt failed", "child", c.Name, "error", perr)
		}
	}
	if d.Clock == nil {
		return errClockMissing
	}
	_, err = lcaux.RecordUnsentAttempt(ctx, d.Store, d.Clock, d.Inbox, c.Parent, conv, c.Name, base, crid, lcaux.ChildDoneRetryLimit)
	return err
}
