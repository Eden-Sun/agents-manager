package lcaux

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type stubClassifier struct {
	heldStart      int
	hasHeldStart   bool
	coldResume     bool
	dismissSurvey  bool
	feedbackSurvey bool
	switchModel    bool
}

func (s stubClassifier) HeldMessagePromptStart(string) (int, bool) {
	return s.heldStart, s.hasHeldStart
}
func (s stubClassifier) HasColdResumeChoice(string) bool { return s.coldResume }
func (s stubClassifier) DaemonDismissesSurvey() bool     { return s.dismissSurvey }
func (s stubClassifier) IsFeedbackSurvey(string) bool    { return s.feedbackSurvey }
func (s stubClassifier) IsSwitchModelDialog(string) bool { return s.switchModel }

type stubDelivery struct {
	calls []struct {
		botID      string
		text       string
		crid       string
		relayFrom  *string
		queueClass string
	}
	errs []error
}

func (d *stubDelivery) PromptRelayedQueueable(_ context.Context, botID, text, clientRequestID string, relayFrom *string, queueClass string) (ports.PromptOut, error) {
	d.calls = append(d.calls, struct {
		botID      string
		text       string
		crid       string
		relayFrom  *string
		queueClass string
	}{botID, text, clientRequestID, relayFrom, queueClass})
	if len(d.errs) > 0 {
		err := d.errs[0]
		d.errs = d.errs[1:]
		if err != nil {
			return ports.PromptOut{}, err
		}
	}
	return ports.PromptOut{TurnID: "t-delivered", MessageID: "m-delivered", Delivery: "queued"}, nil
}

func TestARetiredChildsAlertStateIsDropped(t *testing.T) {
	st := NewAlertState()
	now := ports.MonoTime(1000)
	for _, id := range []string{"alert-gone", "alert-kept"} {
		st.SetSpoken(id, SpokenEntry{Fingerprint: 1, At: now})
		_ = st.EpisodeFor(id)
	}
	st.RetainBots([]string{"alert-kept"})
	if _, ok := st.SpokenSnapshot("alert-gone"); ok {
		t.Fatal("alert-gone should be dropped from spoken")
	}
	if _, ok := st.EpisodeSnapshot("alert-gone"); ok {
		t.Fatal("alert-gone should be dropped from episodes")
	}
	if _, ok := st.SpokenSnapshot("alert-kept"); !ok {
		t.Fatal("alert-kept should remain in spoken")
	}
	if _, ok := st.EpisodeSnapshot("alert-kept"); !ok {
		t.Fatal("alert-kept should remain in episodes")
	}
}

func TestAlertPureFormattingAndClassification(t *testing.T) {
	rmMsg := AlertMessageFor("otafable", "Dangerous rm operation\nDo you want to proceed?\n1. Yes\n2. No")
	if !strings.Contains(rmMsg, "Dangerous rm") || !strings.Contains(rmMsg, "不要替它按 Yes 或送 1") {
		t.Fatalf("missing dangerous rm warning: %s", rmMsg)
	}
	if !strings.HasPrefix(rmMsg, AlertMark) || !strings.HasSuffix(rmMsg, NoticeEnd) {
		t.Fatalf("missing mark/end: %s", rmMsg)
	}

	screen := strings.Join([]string{
		"earlier output",
		"╭───────────────────────────────╮",
		"│ Do you want to proceed?       │",
		"│ 1. Yes                        │",
		"╰───────────────────────────────╯",
		"❯",
		"main | my-bot | claude | 80%",
		"⏸ manual mode on · ← for agents",
		"⏵⏵ bypass permissions on (shift+tab to cycle)",
	}, "\n")
	q, ok := QuestionFromScreen(screen, nil)
	if !ok {
		t.Fatal("expected question")
	}
	if strings.Contains(q, "manual mode on") || strings.Contains(q, "bypass permissions on") || strings.Contains(q, "80%") {
		t.Fatalf("chrome leaked into question: %q", q)
	}
	if !strings.Contains(q, "Do you want to proceed?") {
		t.Fatalf("question missing prompt: %q", q)
	}

	longScreen := strings.Repeat("字", AlertMaxQuestionChars+80)
	longQ, ok := QuestionFromScreen(longScreen, nil)
	if !ok || utf8.RuneCountInString(longQ) != AlertMaxQuestionChars+1 || !strings.HasSuffix(longQ, "…") {
		t.Fatalf("unexpected truncated question len=%d", utf8.RuneCountInString(longQ))
	}

	if _, ok := AlertableQuestion(screen, stubClassifier{coldResume: true}); ok {
		t.Fatal("cold resume should not alert")
	}
	if _, ok := AlertableQuestion(screen, stubClassifier{dismissSurvey: true, feedbackSurvey: true}); ok {
		t.Fatal("dismissible survey should not alert")
	}
	if _, ok := AlertableQuestion(screen, stubClassifier{dismissSurvey: false, feedbackSurvey: true}); !ok {
		t.Fatal("non-dismissed survey must alert")
	}
	if _, ok := AlertableQuestion(screen, stubClassifier{switchModel: true}); ok {
		t.Fatal("switch model dialog should not alert")
	}

	if FenceFor("no ticks") != "```" {
		t.Fatalf("FenceFor(no ticks)=%q", FenceFor("no ticks"))
	}
	if FenceFor("has ```code``` block") != "````" {
		t.Fatalf("FenceFor(code fence)=%q", FenceFor("has ```code``` block"))
	}
	quoted := QuoteLines("Do you want to proceed?\n1. Yes")
	if quoted != "· Do you want to proceed?\n· 1. Yes" {
		t.Fatalf("QuoteLines=%q", quoted)
	}

	t0 := ports.MonoTime(100 * int64(time.Second))
	if !MaySpeak(nil, 1, t0, AlertThrottle) {
		t.Fatal("nil prev must speak")
	}
	prev := &SpokenEntry{Fingerprint: 42, At: t0}
	if MaySpeak(prev, 42, t0+ports.MonoTime(AlertThrottle*2), AlertThrottle) {
		t.Fatal("same fingerprint must not speak")
	}
	if MaySpeak(prev, 99, t0+ports.MonoTime(AlertThrottle-time.Second), AlertThrottle) {
		t.Fatal("different fingerprint inside throttle must not speak")
	}
	if !MaySpeak(prev, 99, t0+ports.MonoTime(AlertThrottle), AlertThrottle) {
		t.Fatal("different fingerprint after throttle must speak")
	}
}

func TestAlertNextAttemptAndDBQueries(t *testing.T) {
	now := time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC)
	if a, ok := NextAttempt(AlertSent{Kind: AlertSentNever}, now); !ok || a != 0 {
		t.Fatalf("Never -> (%d,%v)", a, ok)
	}
	for _, kind := range []AlertSentKind{AlertSentOutstanding, AlertSentDelivered, AlertSentWithdrawn} {
		if _, ok := NextAttempt(AlertSent{Kind: kind}, now); ok {
			t.Fatalf("kind %d should not retry", kind)
		}
	}
	if _, ok := NextAttempt(AlertSent{Kind: AlertSentUndelivered, Attempt: 0, At: now.Add(-AlertRearmCooldown + time.Second)}, now); ok {
		t.Fatal("before cooldown should not retry")
	}
	if a, ok := NextAttempt(AlertSent{Kind: AlertSentUndelivered, Attempt: 0, At: now.Add(-AlertRearmCooldown)}, now); !ok || a != 1 {
		t.Fatalf("after cooldown -> (%d,%v)", a, ok)
	}
	if _, ok := NextAttempt(AlertSent{Kind: AlertSentUndelivered, Attempt: AlertRearmLimit, At: now.Add(-AlertRearmCooldown * 2)}, now); ok {
		t.Fatal("at rearm limit should not retry")
	}

	ctx := context.Background()
	store := openTestCoreStore(t, "")
	parentConv := seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "parent", "claude", "user", nil, nil)
	childConv := seedProjectBotConv(t, store, "p1", "/tmp/p1", "child", "parent-c1", "claude", "child", strPtr("parent"), nil)

	err := store.Write(ctx, func(q db.CoreConn) error {
		pr := db.NewRun("r-parent", "parent", "running", "2026-10-02T09:00:00.000Z")
		pr.AgentStatus = "idle"
		pr.PaneID = strPtr("p-parent")
		if err := db.Insert(ctx, q, &pr); err != nil {
			return err
		}
		cr := db.NewRun("r-child", "child", "running", "2026-10-02T09:00:00.000Z")
		cr.AgentStatus = "blocked"
		cr.PaneID = strPtr("p-child")
		return db.Insert(ctx, q, &cr)
	})
	if err != nil {
		t.Fatal(err)
	}

	blocked, err := BlockedChildren(ctx, store)
	if err != nil || len(blocked) != 1 || blocked[0].BotID != "child" {
		t.Fatalf("BlockedChildren=%+v err=%v", blocked, err)
	}
	pid, child, ok, err := ParentToTell(ctx, store, "child")
	if err != nil || !ok || pid != "parent" || child.ID != "child" {
		t.Fatalf("ParentToTell=(%q,%+v,%v,%v)", pid, child, ok, err)
	}

	err = store.Write(ctx, func(q db.CoreConn) error {
		qt := db.NewTurn("t-queued", childConv, "web", "queued", "2026-10-02T09:10:00.000Z")
		if err := db.Insert(ctx, q, &qt); err != nil {
			return err
		}
		qm := db.NewMessage("m-queued", childConv, "user", AlertMark+"queued notice", "web", "2026-10-02T09:10:00.000Z")
		qm.TurnID = strPtr("t-queued")
		return db.Insert(ctx, q, &qm)
	})
	if err != nil {
		t.Fatal(err)
	}
	if LastInboundIsOurAlert(ctx, store, "child") {
		t.Fatal("queued alert should not silence child")
	}

	err = store.Write(ctx, func(q db.CoreConn) error {
		it := db.NewTurn("t-inflight", childConv, "web", "in_flight", "2026-10-02T09:05:00.000Z")
		if err := db.Insert(ctx, q, &it); err != nil {
			return err
		}
		im := db.NewMessage("m-inflight", childConv, "user", AlertMark+"active notice", "web", "2026-10-02T09:05:00.000Z")
		im.TurnID = strPtr("t-inflight")
		return db.Insert(ctx, q, &im)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !LastInboundIsOurAlert(ctx, store, "child") {
		t.Fatal("in_flight alert must silence cascade")
	}

	base := "child-blocked:child:ep1:deadbeef"
	sent, err := LastAlertSent(ctx, store, "parent", base)
	if err != nil || sent.Kind != AlertSentNever {
		t.Fatalf("expected Never, got %+v err=%v", sent, err)
	}
	err = store.Write(ctx, func(q db.CoreConn) error {
		ft := db.NewTurn("t-fail", parentConv, "web", "failed", "2026-10-02T09:20:00.000Z")
		ft.Delivery = "failed"
		ft.ClientRequestID = strPtr(base)
		ft.CompletedAt = strPtr("2026-10-02T09:21:00.000Z")
		return db.Insert(ctx, q, &ft)
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, err = LastAlertSent(ctx, store, "parent", base)
	if err != nil || sent.Kind != AlertSentUndelivered || sent.Attempt != 0 {
		t.Fatalf("expected Undelivered(0), got %+v err=%v", sent, err)
	}
	err = store.Write(ctx, func(q db.CoreConn) error {
		wm := db.NewMessage("m-wd", parentConv, "system", WithdrawnWhy, "system", "2026-10-02T09:21:01.000Z")
		wm.TurnID = strPtr("t-fail")
		return db.Insert(ctx, q, &wm)
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, err = LastAlertSent(ctx, store, "parent", base)
	if err != nil || sent.Kind != AlertSentWithdrawn {
		t.Fatalf("expected Withdrawn, got %+v err=%v", sent, err)
	}
}

func TestKeepTellingRetriesUntilDelivered(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "parent", "claude", "user", nil, nil)
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "child", "parent-c1", "claude", "child", strPtr("parent"), nil)
	var childRun db.Run
	err := store.Write(ctx, func(q db.CoreConn) error {
		pr := db.NewRun("r-parent", "parent", "running", "2026-10-02T09:00:00.000Z")
		pr.PaneID = strPtr("p-parent")
		if err := db.Insert(ctx, q, &pr); err != nil {
			return err
		}
		cr := db.NewRun("r-child", "child", "running", "2026-10-02T09:00:00.000Z")
		cr.AgentStatus = "blocked"
		cr.PaneID = strPtr("p-child")
		childRun = cr
		return db.Insert(ctx, q, &cr)
	})
	if err != nil {
		t.Fatal(err)
	}

	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC).UnixMilli())
	herdrPort := portstest.NewFakeHerdrPort(nil)
	herdrPort.EnqueueScreen("p-child",
		ports.HerdrPaneRead{Text: "Do you want to proceed?\n1. Yes"},
		ports.HerdrPaneRead{Text: "Do you want to proceed?\n1. Yes"},
	)
	hostRun := portstest.NewFakeHostRuntime(nil)
	hostRun.SetFence("local", ports.HostFence{HostID: "local", Generation: 1})
	hostRun.SetRunSession("r-child", "am")
	delivery := &stubDelivery{errs: []error{errors.New("409 busy"), nil}}
	state := NewAlertState()

	done := make(chan struct{})
	go func() {
		KeepTelling(ctx, AlertDeps{
			Store:    store,
			State:    state,
			Clock:    clock,
			Herdr:    herdrPort,
			HostRun:  hostRun,
			Delivery: delivery,
		}, childRun, []time.Duration{5 * time.Second})
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(5 * time.Second)
	<-done

	if len(delivery.calls) != 2 {
		t.Fatalf("delivery calls=%d, want 2", len(delivery.calls))
	}
	if delivery.calls[0].crid != delivery.calls[1].crid {
		t.Fatalf("retry changed crid: %q vs %q", delivery.calls[0].crid, delivery.calls[1].crid)
	}
	release := state.StartWorking("child")
	if !state.IsWorking("child") {
		t.Fatal("expected IsWorking=true")
	}
	release()
	if state.IsWorking("child") {
		t.Fatal("expected IsWorking=false after release")
	}
}

func TestAlertRemoteAdoptedChildUsesProjectHostAndSkipsHandedOffAndDeadParent(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	now := "2026-10-02T09:00:00.000Z"
	err := store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-rem', '/srv/rem', 'rem', 'm4p', ?)`, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, handed_off_to, created_at) VALUES ('p-ho', '/srv/ho', 'ho', 'm4p', 'other', ?)`, now); err != nil {
			return err
		}
		for _, spec := range []struct {
			proj, id, name, managedBy string
			parent                    *string
		}{
			{"p-rem", "parent-rem", "parent-rem", "user", nil},
			{"p-rem", "child-rem", "parent-rem-c1", "child", strPtr("parent-rem")},
			{"p-rem", "parent-dead", "parent-dead", "user", nil},
			{"p-rem", "child-orphan", "parent-dead-c1", "child", strPtr("parent-dead")},
			{"p-ho", "parent-ho", "parent-ho", "user", nil},
			{"p-ho", "child-ho", "parent-ho-c1", "child", strPtr("parent-ho")},
		} {
			b := db.NewBot(spec.id, spec.proj, spec.name, "claude", "tok-"+spec.id, now)
			b.ManagedBy = spec.managedBy
			b.ParentBotID = spec.parent
			if err := db.Insert(ctx, q, &b); err != nil {
				return err
			}
			c := db.NewConversation("conv-"+spec.id, spec.id, now)
			if err := db.Insert(ctx, q, &c); err != nil {
				return err
			}
		}
		for _, rspec := range []struct {
			id, bot, status, pane string
			adopted               int64
		}{
			{"r-p-rem", "parent-rem", "idle", "pane-p-rem", 0},
			{"r-c-rem", "child-rem", "blocked", "pane-c-rem", 1},
			{"r-c-orphan", "child-orphan", "blocked", "pane-c-orphan", 0},
			{"r-p-ho", "parent-ho", "idle", "pane-p-ho", 0},
			{"r-c-ho", "child-ho", "blocked", "pane-c-ho", 1},
		} {
			r := db.NewRun(rspec.id, rspec.bot, "running", now)
			r.AgentStatus = rspec.status
			r.PaneID = strPtr(rspec.pane)
			r.Adopted = rspec.adopted
			if err := db.Insert(ctx, q, &r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, ok, err := ParentToTell(ctx, store, "child-orphan"); err != nil || ok {
		t.Fatalf("child with dead parent must not alert: ok=%v err=%v", ok, err)
	}

	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC).UnixMilli())
	herdrPort := portstest.NewFakeHerdrPort(nil)
	herdrPort.EnqueueScreen("pane-c-rem", ports.HerdrPaneRead{Text: "Bash command\n  ls -la\nDo you want to proceed?\n1. Yes"})
	herdrPort.EnqueueScreen("pane-c-ho", ports.HerdrPaneRead{Text: "Do you want to proceed?\n1. Yes"})
	hostRun := portstest.NewFakeHostRuntime(nil)
	hostRun.SetFence("m4p", ports.HostFence{HostID: "m4p", Generation: 7})
	hostRun.SetRunSession("r-c-rem", "am-m4p")
	hostRun.SetRunSession("r-c-ho", "am-m4p")
	delivery := &stubDelivery{}
	deps := AlertDeps{
		Store:    store,
		State:    NewAlertState(),
		Clock:    clock,
		Herdr:    herdrPort,
		HostRun:  hostRun,
		Delivery: delivery,
	}

	KeepTelling(ctx, deps, db.Run{ID: "r-c-rem", BotID: "child-rem"}, nil)
	if len(delivery.calls) != 1 || delivery.calls[0].botID != "parent-rem" {
		t.Fatalf("expected remote adopted child to alert via m4p fence, calls=%+v", delivery.calls)
	}
	calls := herdrPort.CallsSnapshot()
	if len(calls) != 1 || calls[0].Fence.HostID != "m4p" {
		t.Fatalf("expected PaneRead on m4p fence, got %+v", calls)
	}

	KeepTelling(ctx, deps, db.Run{ID: "r-c-ho", BotID: "child-ho"}, nil)
	if len(delivery.calls) != 1 {
		t.Fatalf("handed-off project child must be skipped, calls=%+v", delivery.calls)
	}

	heldScreen := strings.Join([]string{
		"Message held",
		"older duplicated title",
		"Message held",
		"actual held prompt body",
		"1. Send now",
	}, "\n")
	cropped, ok := QuestionFromScreen(heldScreen, stubClassifier{heldStart: 2, hasHeldStart: true})
	if !ok || strings.Contains(cropped, "older duplicated title") || !strings.Contains(cropped, "actual held prompt body") {
		t.Fatalf("held crop failed: %q (ok=%v)", cropped, ok)
	}
}

func TestThePeriodicSweepTellsTheParentAboutAChildWhoseBlockedEdgeWasMissed(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "parent", "claude", "user", nil, nil)
	seedProjectBotConv(t, store, "p1", "/tmp/p1", "child", "parent-c1", "claude", "child", strPtr("parent"), nil)
	if err := store.Write(ctx, func(q db.CoreConn) error {
		pr := db.NewRun("r-parent", "parent", "running", "2026-10-02T09:00:00.000Z")
		pr.PaneID = strPtr("p-parent")
		if err := db.Insert(ctx, q, &pr); err != nil {
			return err
		}
		cr := db.NewRun("r-child", "child", "running", "2026-10-02T09:00:00.000Z")
		cr.AgentStatus = "blocked"
		cr.PaneID = strPtr("p-child")
		return db.Insert(ctx, q, &cr)
	}); err != nil {
		t.Fatal(err)
	}
	herdrPort := portstest.NewFakeHerdrPort(nil)
	for range 4 {
		herdrPort.EnqueueScreen("p-child", ports.HerdrPaneRead{Text: "Do you want to proceed?\n1. Yes"})
	}
	hostRun := portstest.NewFakeHostRuntime(nil)
	hostRun.SetFence("local", ports.HostFence{HostID: "local", Generation: 1})
	hostRun.SetRunSession("r-child", "am")
	delivery := &queueingDelivery{store: store}
	deps := AlertDeps{Store: store, State: NewAlertState(), Clock: portstest.NewFakeClock(time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC).UnixMilli()),
		Herdr: herdrPort, HostRun: hostRun, Delivery: delivery}
	inline := func(_ string, fn func(context.Context)) { fn(ctx) }
	sweep := func() int { return SweepChildAlerts(ctx, deps, inline, nil) }

	release := deps.State.StartWorking("child")
	if n := sweep(); n != 0 {
		t.Fatalf("那一條邊的通知工作還在跑：不再開一個, got %d", n)
	}
	release()
	if n := sweep(); n != 1 {
		t.Fatalf("sweep started %d", n)
	}
	if len(delivery.calls) != 1 {
		t.Fatalf("parent 最終收到一次, got %d", len(delivery.calls))
	}
	if deps.State.IsWorking("child") {
		t.Fatal("the sweep's working mark is released when it finishes")
	}
	sweep()
	if len(delivery.calls) != 1 {
		t.Fatalf("同一次 blocked 再掃不重送, got %d", len(delivery.calls))
	}
	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET agent_status='idle' WHERE bot_id='child'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	deps.State.Forget("child")
	if n := sweep(); n != 0 {
		t.Fatalf("已經不 blocked 的不補, got %d", n)
	}
	if len(delivery.calls) != 1 {
		t.Fatal("不補送舊問題")
	}
}

type queueingDelivery struct {
	store *db.CoreStore
	calls []string
}

func (d *queueingDelivery) PromptRelayedQueueable(ctx context.Context, botID, text, crid string, _ *string, _ string) (ports.PromptOut, error) {
	d.calls = append(d.calls, crid)
	err := d.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, client_request_id, created_at) VALUES (?,?,'external','queued','pending',?,?,?)",
			db.NewULID(), "conv-"+botID, text, crid, db.Now())
		return err
	})
	return ports.PromptOut{Delivery: "queued"}, err
}
