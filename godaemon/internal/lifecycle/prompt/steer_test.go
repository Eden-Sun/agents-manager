package prompt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type steerFakes struct {
	store     *db.CoreStore
	presses   int
	typed     []string
	result    delivery.Delivered
	insertErr error
}

func (f *steerFakes) SteerDelivery(_ context.Context, guard ports.BotLockGuard, _ queue.RunClient, _ db.Run, bot db.Bot, text string, _ queue.Plan) (queue.Delivered, error) {
	if guard == nil || !guard.Held() || string(guard.BotID()) != bot.ID {
		return delivery.Delivered{}, queue.ErrBotLockNotHeld
	}
	f.typed = append(f.typed, text)
	f.presses++
	return f.result, nil
}

func (f *steerFakes) InsertSupplement(ctx context.Context, botID string, turn db.Turn, text string, relay RelaySrc) (db.Message, error) {
	if f.insertErr != nil {
		return db.Message{}, f.insertErr
	}
	id := db.NewULID()
	err := f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, insertSupplementSQ, id, turn.ConversationID, turn.ID, text, relay.From, relay.Unverified, relay.Auth, relay.ReplyJSON, db.Now())
		return err
	})
	return db.Message{ID: id}, err
}

type steerAttach struct {
	*orchFakes
	bound map[string]string
	store *db.CoreStore
	fail  bool
}

func (a *steerAttach) Bind(ctx context.Context, msgID string, files []Attachment) error {
	return a.store.Write(ctx, func(q db.CoreConn) error { return a.BindTx(ctx, q, msgID, files) })
}

func (a *steerAttach) BindTx(ctx context.Context, q db.CoreConn, msgID string, files []Attachment) error {
	if a.fail {
		return errors.New("attachment binding failed")
	}
	for _, f := range files {
		a.bound[f.ID] = msgID
	}
	if len(files) == 0 {
		return nil
	}
	items := make([]map[string]any, len(files))
	for i, f := range files {
		items[i] = map[string]any{"id": f.ID, "name": f.Name, "mime": f.Mime, "size": f.Size, "path": f.Path}
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE messages SET attachments_json = ? WHERE id = ?", string(payload), msgID)
	return err
}

type steerEnv struct {
	*orchEnv
	sf *steerFakes
	at *steerAttach
	s  *Steerer
}

func newSteerEnv(t *testing.T, kind string, seed ...string) *steerEnv {
	t.Helper()
	e := newOrchEnv(t, kind, seed...)
	sf := &steerFakes{store: e.store, result: delivery.Delivered{Kind: delivery.Submitted}}
	at := &steerAttach{orchFakes: e.f, bound: map[string]string{}, store: e.store}
	s, err := NewSteerer(SteerDeps{Store: e.store, Delivery: e.f, ClaudeSteer: sf, Draft: e.f, Supplements: sf, Attach: at, Prompts: e.o.d.Prompts})
	if err != nil {
		t.Fatal(err)
	}
	e.o.d.Steer = s
	e.busy(t)
	exec(t, e.store, "UPDATE runs SET agent_status='working' WHERE id='r'")
	return &steerEnv{orchEnv: e, sf: sf, at: at, s: s}
}

const claudeSteerStatus = `UPDATE runs SET status_json='{"version":"2.1.336 (Claude Code)","model_name":"Opus"}' WHERE id='r';`

func newClaudeSteer(t *testing.T) *steerEnv {
	e := newSteerEnv(t, "claude", claudeSteerStatus)
	e.client.setScreen("❯ \n")
	return e
}

func newCodexSteer(t *testing.T, version *string, launched *int) *steerEnv {
	seed := ""
	if launched != nil {
		seed = "UPDATE runs SET codex_instant_interrupt=" + map[int]string{0: "0", 1: "1"}[*launched] + " WHERE id='r';"
	}
	e := newSteerEnv(t, "codex", seed)
	e.f.codexOn = true
	e.f.codexVersion = version
	return e
}

func one() *int { v := 1; return &v }

func (e *steerEnv) sendNow(text, crid string, attachments []string, from *string) (ports.PromptOut, error) {
	return e.o.PromptFromAPI(bg(), "b", text, crid, attachments, TrustedRelay(from), true, nil)
}

func (e *steerEnv) supplements(t *testing.T) int64 {
	return scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE role='user' AND sent_via='supplement'")
}

func (e *steerEnv) running(t *testing.T) {
	t.Helper()
	eq(t, scalarString(t, e.store, "SELECT status FROM turns WHERE id='busy'"), "in_flight", "舊回合照跑")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE turn_id='busy' AND role='system'"), int64(0), "不留被插隊打斷的說明")
}

func TestAClaudeSteerJoinsTheRunningTurnWithoutInterruptingIt(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	out, err := e.sendNow("改方向", "cl-steer", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "steered")
	eq(t, out.TurnID, "busy")
	eq(t, out.Delivery, "ok")
	e.running(t)
	eq(t, e.turns(t), int64(1), "不建新回合")
	eq(t, scalarString(t, e.store, "SELECT sent_via || '|' || turn_id FROM messages WHERE id=?", out.MessageID), "supplement|busy")
	eq(t, e.sf.presses, 1)
	eq(t, e.f.called("execute"), 0, "claude steer 走 send-now 鍵，不走一般送出")
}

func TestRetryingAClaudeSteerDoesNotTypeItTwice(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	first, err := e.sendNow("改方向", "cl-retry", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.sendNow("改方向", "cl-retry", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.MessageID+"|"+*again.SendNow, first.MessageID+"|steered")
	eq(t, e.sf.presses, 1)
	eq(t, e.supplements(t), int64(1))
}

func TestAClaudeSteerWhoseKeyNeverLandedIsNotRecordedAsInserted(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	e.sf.result = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "key_did_not_land", Retry: true}
	_, err := e.sendNow("改方向", "cl-lost", nil, nil)
	b := lcBody(t, err)
	eq(t, lcKind(err), ports.LcConflict, err)
	eq(t, b["sent"], any(false))
	eq(t, b["retryable"], any(true))
	e.running(t)
	eq(t, e.supplements(t), int64(0))
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM codex_steers"), int64(0), "沒送出的不留帳，同一個 request id 可原樣重送")
}

func TestAClaudeSteerTypesTheAttachmentPathAndKeepsItsAttachmentAndRelay(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	peer := "peer-bot"
	out, err := e.sendNow("看這張圖", "cl-steer-att", []string{"img"}, &peer)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "steered")
	eq(t, len(e.sf.typed), 1)
	eq(t, strings.Contains(e.sf.typed[0], "/tmp/img.png"), true, e.sf.typed)
	eq(t, e.at.bound["img"], out.MessageID)
	eq(t, scalarString(t, e.store, "SELECT relay_from || '|' || sent_via FROM messages WHERE id=?", out.MessageID), "peer-bot|supplement")
	frames := supplementFrames(e, out.MessageID)
	eq(t, len(frames), 1, "exactly one supplement frame")
	eq(t, frames[0].AttachmentsJSON != nil && strings.Contains(*frames[0].AttachmentsJSON, `"img"`), true, "emitted supplement carries its attachment")
}

func supplementFrames(e *steerEnv, messageID string) []*db.Message {
	var out []*db.Message
	for _, ev := range e.orchEnv.sf.events {
		if ev.kind != "message_added" {
			continue
		}
		m, ok := ev.payload["message"].(*db.Message)
		if ok && m.ID == messageID {
			out = append(out, m)
		}
	}
	return out
}

func TestSteerBindFailurePublishesRowThenRepairPublishesAttachmentsOnce(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	peer := "peer-bot"
	e.at.fail = true
	if _, err := e.sendNow("看這張圖", "cl-steer-bindfail", []string{"img"}, &peer); err == nil {
		t.Fatal("bind failure must be uncommitted")
	}
	msgID := scalarString(t, e.store, "SELECT id FROM messages WHERE role='user' AND sent_via='supplement'")
	frames := supplementFrames(e, msgID)
	eq(t, len(frames), 1, "bind failure still announces the committed row")
	eq(t, frames[0].AttachmentsJSON == nil || !strings.Contains(*frames[0].AttachmentsJSON, `"img"`), true, "first frame has no attachment yet")

	e.at.fail = false
	out, err := e.sendNow("看這張圖", "cl-steer-bindfail", []string{"other"}, &peer)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.MessageID, msgID)
	frames = supplementFrames(e, msgID)
	eq(t, len(frames), 2, "repair publishes the attachments")
	eq(t, frames[1].AttachmentsJSON != nil && strings.Contains(*frames[1].AttachmentsJSON, `"img"`), true, "repair binds the original attachment, not the retry's")
	eq(t, strings.Contains(*frames[1].AttachmentsJSON, `"other"`), false, "retry ids do not replace the originals")

	if _, err := e.sendNow("看這張圖", "cl-steer-bindfail", []string{"img"}, &peer); err != nil {
		t.Fatal(err)
	}
	eq(t, len(supplementFrames(e, msgID)), 2, "completed replay emits no further frame")
}

func TestAgySteerBindFailureAfterRestartRepairsWithoutSecondBareMessage(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	peer := "peer-bot"
	e.at.fail = true
	if _, err := e.sendNow("看這張圖", "agy-restart", []string{"img"}, &peer); err == nil {
		t.Fatal("bind failure must be uncommitted")
	}
	msgID := scalarString(t, e.store, "SELECT id FROM messages WHERE role='user' AND sent_via='supplement'")
	eq(t, len(supplementFrames(e, msgID)), 1, "bind failure publishes the bare row once")
	eq(t, scalarInt(t, e.store, "SELECT attachments_bound FROM codex_steers WHERE client_request_id='agy-restart'"), int64(0), "row stays unbound until repaired")

	e.s.forgetMemo(steerKey{"b", "agy-restart"})
	agy := db.Bot{ID: "b", Name: "b", Kind: "agy"}
	retry := func() (*ports.PromptOut, error) {
		return e.s.Replay(bg(), agy, "看這張圖", "agy-restart", []Attachment{{ID: "img"}}, TrustedRelay(&peer))
	}
	if _, err := retry(); err == nil {
		t.Fatal("second bind failure after restart must stay uncommitted")
	}
	eq(t, len(supplementFrames(e, msgID)), 1, "a retry whose bind fails again publishes no second bare message")

	e.at.fail = false
	out, err := retry()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.MessageID, msgID)
	eq(t, len(supplementFrames(e, msgID)), 2, "repair publishes the attachments")
	eq(t, e.at.bound["img"], msgID, "repair binds the retry's attachment after restart")
	eq(t, scalarInt(t, e.store, "SELECT attachments_bound FROM codex_steers WHERE client_request_id='agy-restart'"), int64(1), "repaired row is marked bound")

	if _, err := retry(); err != nil {
		t.Fatal(err)
	}
	eq(t, len(supplementFrames(e, msgID)), 2, "completed repair emits no further frame")
}

const boundRefusedSeed = "CREATE TABLE steer_test_switch (refuse INTEGER); INSERT INTO steer_test_switch VALUES (0);" +
	"CREATE TRIGGER steer_bound_refused BEFORE UPDATE OF attachments_bound ON codex_steers WHEN NEW.attachments_bound = 1 AND EXISTS(SELECT 1 FROM steer_test_switch WHERE refuse = 1) BEGIN SELECT RAISE(ABORT,'bound flag refused'); END;"

func agyFailedBindAfterRestart(t *testing.T, crid string, seed ...string) (*steerEnv, string, string) {
	t.Helper()
	e := newSteerEnv(t, "claude", append([]string{claudeSteerStatus}, seed...)...)
	e.client.setScreen("❯ \n")
	peer := "peer-bot"
	e.at.fail = true
	if _, err := e.sendNow("看這張圖", crid, []string{"img"}, &peer); err == nil {
		t.Fatal("bind failure must be uncommitted")
	}
	msgID := scalarString(t, e.store, "SELECT id FROM messages WHERE role='user' AND sent_via='supplement'")
	e.at.fail = false
	e.s.forgetMemo(steerKey{"b", crid})
	return e, msgID, peer
}

func agyRetry(e *steerEnv, crid, peer string, files []Attachment) (*ports.PromptOut, error) {
	return e.s.Replay(bg(), db.Bot{ID: "b", Name: "b", Kind: "agy"}, "看這張圖", crid, files, TrustedRelay(&peer))
}

func TestAgySteerRetryAfterRestartWithoutAttachmentsBindsTheStoredOriginals(t *testing.T) {
	t.Parallel()
	e, msgID, peer := agyFailedBindAfterRestart(t, "agy-lost")
	out, err := agyRetry(e, "agy-lost", peer, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, out.MessageID, msgID)
	eq(t, len(supplementFrames(e, msgID)), 2, "repair publishes the stored attachment")
	stored := scalarString(t, e.store, "SELECT attachments_json FROM messages WHERE id=?", msgID)
	eq(t, strings.Contains(stored, `"id":"img"`), true, "the stored original is bound although the retry carries none")
	eq(t, scalarInt(t, e.store, "SELECT attachments_bound FROM codex_steers WHERE client_request_id='agy-lost'"), int64(1), "row is marked bound")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM codex_steers WHERE client_request_id='agy-lost' AND pending_attachments_json IS NULL"), int64(1), "stored ids are cleared once bound")
}

func TestAgySteerRetryAfterRestartWithAnotherAttachmentBindsOnlyTheStoredOriginal(t *testing.T) {
	t.Parallel()
	e, msgID, peer := agyFailedBindAfterRestart(t, "agy-swap")
	if _, err := agyRetry(e, "agy-swap", peer, []Attachment{{ID: "other", Name: "other.png"}}); err != nil {
		t.Fatal(err)
	}
	stored := scalarString(t, e.store, "SELECT attachments_json FROM messages WHERE id=?", msgID)
	eq(t, strings.Contains(stored, `"id":"img"`), true, "the original attachment is bound")
	eq(t, strings.Contains(stored, `"other"`), false, "the retry's attachment never reaches the message")
	eq(t, e.at.bound["other"], "", "the retry's attachment is not bound at all")
}

func TestAgySteerBoundFlagAndAttachmentBindCommitTogether(t *testing.T) {
	t.Parallel()
	e, msgID, peer := agyFailedBindAfterRestart(t, "agy-atomic", boundRefusedSeed)
	exec(t, e.store, "UPDATE steer_test_switch SET refuse = 1")
	if _, err := agyRetry(e, "agy-atomic", peer, nil); err == nil {
		t.Fatal("a refused bound flag must leave the retry uncommitted")
	}
	eq(t, len(supplementFrames(e, msgID)), 1, "no repair frame for an uncommitted bind")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM messages WHERE id='"+msgID+"' AND attachments_json IS NULL"), int64(1), "the attachment bind rolled back with the flag")
	eq(t, scalarInt(t, e.store, "SELECT attachments_bound FROM codex_steers WHERE client_request_id='agy-atomic'"), int64(0), "row stays unbound")

	exec(t, e.store, "UPDATE steer_test_switch SET refuse = 0")
	if _, err := agyRetry(e, "agy-atomic", peer, nil); err != nil {
		t.Fatal(err)
	}
	stored := scalarString(t, e.store, "SELECT attachments_json FROM messages WHERE id=?", msgID)
	eq(t, strings.Contains(stored, `"id":"img"`), true, "the next retry binds the stored original")
	eq(t, len(supplementFrames(e, msgID)), 2)
}

func TestSteerCompletedReplayDoesNotRebindOrRepublish(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	out, err := e.sendNow("看這張圖", "cl-steer-done", []string{"img"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(supplementFrames(e, out.MessageID)), 1)

	again, err := e.sendNow("看這張圖", "cl-steer-done", []string{"other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.MessageID, out.MessageID)
	eq(t, len(supplementFrames(e, out.MessageID)), 1, "completed replay publishes nothing")
	eq(t, e.at.bound["other"], "", "completed replay binds nothing")
	stored := scalarString(t, e.store, "SELECT attachments_json FROM messages WHERE id=?", out.MessageID)
	eq(t, strings.Contains(stored, `"img"`), true, "original attachment stays")
	eq(t, strings.Contains(stored, `"other"`), false, "retry attachment does not replace it")
}

func TestAClaudeSteerWhoseBoxEmptiedWithoutProofIsUnverified(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	e.sf.result = delivery.Delivered{Kind: delivery.Unverified}
	out, err := e.sendNow("改方向", "cl-unverified", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow+"|"+out.Delivery, "steered|unverified")
	e.running(t)
	eq(t, e.sf.presses, 1)
}

func TestAClaudeSteerWhoseConfirmFailsAfterTheKeyIsNotRetyped(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	e.sf.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "send_now_unconfirmed"}
	first, err := e.sendNow("改方向", "cl-confirm-fail", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *first.SendNow+"|"+first.Delivery, "steered|unknown")
	if _, err := e.sendNow("改方向", "cl-confirm-fail", nil, nil); err != nil {
		t.Fatal(err)
	}
	eq(t, e.sf.presses, 1)
}

func TestCodexSendNowIsRefusedAsBeforeWhileTheCanaryIsOff(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, nil)
	e.f.codexOn = false
	_, err := e.sendNow("改方向", "cx-off", nil, nil)
	eq(t, lcBody(t, err)["send_now_refused"], any("send_now_unsupported_kind"))
	e.noDelivery(t)
	e.running(t)
}

func TestACodexRunLaunchedWithoutTheFlagIsRefusedWithRestartNeeded(t *testing.T) {
	t.Parallel()
	zero := 0
	for _, stamp := range []*int{nil, &zero} {
		v := "0.164.0"
		e := newCodexSteer(t, &v, stamp)
		_, err := e.sendNow("改方向", "cx-null", nil, nil)
		b := lcBody(t, err)
		eq(t, b["send_now_refused"], any("send_now_codex_restart_needed"))
		eq(t, strings.Contains(b["send_now_message"].(string), "重啟這顆 bot"), true, b)
		e.noDelivery(t)
		e.running(t)
	}
}

func TestTheLaunchStampChangesNothingWhileTheCanaryIsOff(t *testing.T) {
	t.Parallel()
	v := "0.164.0"
	e := newCodexSteer(t, &v, one())
	e.f.codexOn = false
	_, err := e.sendNow("改方向", "cx-off-1", nil, nil)
	eq(t, lcBody(t, err)["send_now_refused"], any("send_now_unsupported_kind"))
	e.noDelivery(t)
}

func TestACodexSteerJoinsTheRunningTurnWithoutInterruptingIt(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	out, err := e.sendNow("改方向", "cx-steer", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "steered")
	eq(t, out.TurnID, "busy")
	eq(t, out.Delivery, "ok")
	e.running(t)
	eq(t, e.turns(t), int64(1))
	eq(t, scalarString(t, e.store, "SELECT sent_via || '|' || turn_id FROM messages WHERE id=?", out.MessageID), "supplement|busy")
	eq(t, e.f.called("execute"), 1, "codex 走一般 Enter")
	eq(t, e.sf.presses, 0, "沒有 send-now 鍵")
}

func TestRetryingACodexSteerDoesNotTypeItTwice(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	first, _ := e.sendNow("改方向", "cx-retry", nil, nil)
	again, err := e.sendNow("改方向", "cx-retry", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.MessageID+"|"+*again.SendNow, first.MessageID+"|steered")
	eq(t, e.f.called("execute"), 1)
	eq(t, e.supplements(t), int64(1))
}

func TestASteerReplayedAfterTheMemoIsLostDoesNotTypeAgain(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	first, _ := e.sendNow("改方向", "cx-lost", nil, nil)
	e.s.forgetMemo(steerKey{"b", "cx-lost"})
	again, err := e.sendNow("改方向", "cx-lost", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, again.TurnID+"|"+again.MessageID+"|"+*again.SendNow, first.TurnID+"|"+first.MessageID+"|steered")
	eq(t, e.f.called("execute"), 1)
	eq(t, e.supplements(t), int64(1))
	eq(t, scalarString(t, e.store, "SELECT delivery || '|' || message_id FROM codex_steers WHERE bot_id='b' AND client_request_id='cx-lost'"), first.Delivery+"|"+first.MessageID)
}

func TestASteerReplayedWithDifferentTextIsRefused(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	if _, err := e.sendNow("改方向", "cx-diff", nil, nil); err != nil {
		t.Fatal(err)
	}
	e.s.forgetMemo(steerKey{"b", "cx-diff"})
	_, err := e.sendNow("完全不同的一句", "cx-diff", nil, nil)
	eq(t, conflictReason(t, err), steerReusedMsg)
	eq(t, e.f.called("execute"), 1)
}

func TestAnUncommittedSteerIsOnlyRecordedOnReplay(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	e.sf.insertErr = errors.New("disk hiccup")
	_, err := e.sendNow("改方向", "cx-unc", nil, nil)
	eq(t, lcKind(err), ports.LcUncommitted, err)
	e.s.forgetMemo(steerKey{"b", "cx-unc"})
	e.sf.insertErr = nil
	out, err := e.sendNow("改方向", "cx-unc", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "steered")
	eq(t, e.f.called("execute"), 1, "重送只補記，不重打")
	eq(t, e.supplements(t), int64(1))
	eq(t, scalarString(t, e.store, "SELECT message_id FROM codex_steers WHERE bot_id='b' AND client_request_id='cx-unc'"), out.MessageID)
}

func TestACodexSteerWhoseMessageCouldNotBeSavedIsNotTypedAgainOnRetry(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	e.sf.insertErr = errors.New("disk hiccup")
	_, err := e.sendNow("改方向", "cx-db", nil, nil)
	b := lcBody(t, err)
	eq(t, b["error"], any(sendNowUncommitted))
	eq(t, b["sent"], any(true))
	e.sf.insertErr = nil
	out, err := e.sendNow("改方向", "cx-db", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "steered")
	eq(t, out.MessageID != "", true)
	eq(t, e.f.called("execute"), 1)
}

func TestACodexSteerNeedsAKnownNewEnoughVersion(t *testing.T) {
	t.Parallel()
	old := "0.158.9"
	for _, tc := range []struct {
		v    *string
		want string
	}{{&old, "send_now_codex_too_old"}, {nil, "send_now_codex_version_unknown"}} {
		e := newCodexSteer(t, tc.v, one())
		_, err := e.sendNow("改方向", "cx-ver", nil, nil)
		eq(t, lcBody(t, err)["send_now_refused"], any(tc.want))
		e.noDelivery(t)
	}
}

func TestAPlainCodexPromptStillWaitsWhileTheCanaryIsOn(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	_, err := e.o.PromptRelayed(bg(), "b", "一般一句", "cx-plain", nil, nil)
	eq(t, conflictReason(t, err), "a turn is already in flight")
	e.noDelivery(t)
}

func TestACodexSendNowWhileIdleIsAPlainSend(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	exec(t, e.store, "DELETE FROM turns WHERE id='busy'")
	exec(t, e.store, "UPDATE runs SET agent_status='idle' WHERE id='r'")
	out, err := e.sendNow("現在做這個", "cx-idle", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *out.SendNow, "idle")
	eq(t, e.turns(t), int64(1))
	eq(t, scalarString(t, e.store, "SELECT IFNULL(sent_via,'-') FROM messages WHERE id=?", out.MessageID), "-")
}

func TestASteerThatHerdrRefusedLeavesNoLedgerAndIsRetryable(t *testing.T) {
	t.Parallel()
	v := "0.159.0"
	e := newCodexSteer(t, &v, one())
	e.f.result = delivery.Delivered{Kind: delivery.NotAttempted, Reason: "pane_send_refused", Retry: true}
	_, err := e.sendNow("改方向", "cx-refused", nil, nil)
	eq(t, conflictReason(t, err), "pane_send_refused")
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM codex_steers"), int64(0))
	e.f.result = delivery.Delivered{Kind: delivery.Submitted}
	if _, err := e.sendNow("改方向", "cx-refused", nil, nil); err != nil {
		t.Fatal(err)
	}
	eq(t, e.f.called("execute"), 2)
}

func TestASteerWithoutTheBotLockTypesNothing(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	run := fetchRun(t, e.store, "r")
	bot := fetchBot(t, e.store, "b")
	_, err := e.s.Steer(bg(), nil, e.client, run, bot, db.Turn{ID: "busy"}, "x", "x", "no-lock", queue.ClaudeSteer, nil, TrustedRelay(nil), "")
	eq(t, err != nil, true)
	eq(t, e.sf.presses, 0)
	eq(t, scalarInt(t, e.store, "SELECT COUNT(*) FROM codex_steers"), int64(0))
}

func TestSteerTextHashCoversTheReplyQuote(t *testing.T) {
	t.Parallel()
	q := `{"id":"m1"}`
	eq(t, SteerTextHash("a", nil) != SteerTextHash("a", &q), true)
	eq(t, SteerTextHash("a", nil), "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb")
}

func TestNewSteererRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewSteerer(SteerDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}

func TestAClaudeSteerWhoseTypingWentUnansweredIsNotRetyped(t *testing.T) {
	t.Parallel()
	e := newClaudeSteer(t)
	e.sf.result = delivery.Delivered{Kind: delivery.Unproven, Reason: "typing_unanswered"}
	first, err := e.sendNow("改方向", "cl-typing-lost", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *first.SendNow+"|"+first.Delivery, "steered|unknown")
	if _, err := e.sendNow("改方向", "cl-typing-lost", nil, nil); err != nil {
		t.Fatal(err)
	}
	eq(t, e.sf.presses, 1, "輸入框裡可能已經有這一句，重送不再打一次")
}

func TestASteerRetriedAfterItsTurnEndedIsAnsweredWithoutTypingAgain(t *testing.T) {
	t.Parallel()
	for _, lostMemo := range []bool{false, true} {
		e := newClaudeSteer(t)
		first, err := e.sendNow("改方向", "cl-late", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, e.store, "UPDATE turns SET status='completed', completed_at='2026-01-01T00:00:09.000Z' WHERE id='busy'")
		exec(t, e.store, "UPDATE runs SET agent_status='idle' WHERE id='r'")
		if lostMemo {
			e.s.forgetMemo(steerKey{"b", "cl-late"})
		}
		calls := len(e.f.calls)
		again, err := e.sendNow("改方向", "cl-late", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, again.MessageID+"|"+again.TurnID+"|"+*again.SendNow, first.MessageID+"|busy|steered")
		eq(t, e.sf.presses, 1)
		eq(t, e.f.called("execute"), 0, e.f.calls[calls:])
		eq(t, e.turns(t), int64(1))
		eq(t, e.supplements(t), int64(1))
		if _, err := e.sendNow("別的字", "cl-late", nil, nil); lcKind(err) != ports.LcConflict {
			t.Fatal(err)
		}
	}
}
