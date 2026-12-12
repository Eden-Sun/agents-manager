package main

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type s17PromptCall struct {
	bot, text, key, from, auth string
	attachments                []string
	notice                     bool
}

type s17AlertCall struct {
	key, kind         string
	project, bot, run string
	payload           map[string]any
}

type s17SweepEffects struct {
	prompts     []s17PromptCall
	turns       []s17PromptCall
	alerts      []s17AlertCall
	redirects   [][5]string
	digestReads [][2]string
	err         error
}

func s17String(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (e *s17SweepEffects) PromptQueueIfBusy(_ context.Context, bot, text, key string, files []string, src relay.RelaySrc) (ports.PromptOut, error) {
	e.prompts = append(e.prompts, s17PromptCall{
		bot: bot, text: text, key: key, attachments: append([]string(nil), files...),
		from: s17String(src.From), auth: s17String(src.Auth), notice: src.DaemonNotice,
	})
	return ports.PromptOut{}, e.err
}

func (e *s17SweepEffects) PromptRelayedQueueable(_ context.Context, bot ports.BotID, text, key string, from *string, class ports.QueueClass) (ports.PromptOut, error) {
	e.turns = append(e.turns, s17PromptCall{bot: bot, text: text, key: key, from: s17String(from), auth: string(class)})
	return ports.PromptOut{}, e.err
}

func (e *s17SweepEffects) PushInbox(_ context.Context, key, kind string, project, bot, run *string, payload map[string]any) error {
	e.alerts = append(e.alerts, s17AlertCall{key, kind, s17String(project), s17String(bot), s17String(run), payload})
	return nil
}

func (e *s17SweepEffects) RedirectToDeputy(_ context.Context, project, manager, deputy, req, text string) error {
	e.redirects = append(e.redirects, [5]string{project, manager, deputy, req, text})
	return nil
}

func (e *s17SweepEffects) DigestLines(_ context.Context, project, deputy string) ([]string, error) {
	e.digestReads = append(e.digestReads, [2]string{project, deputy})
	return nil, nil
}

type s17Policy struct{}

func (s17Policy) PromptAllowed(context.Context, string, string, relay.Admission) error { return nil }

func (s17Policy) PromptBasis(context.Context, string, string, relay.Admission) (*string, error) {
	basis := "specialist:p"
	return &basis, nil
}

type s17Fixture struct {
	*core
	clock   *portstest.FakeClock
	effects *s17SweepEffects
}

func s17Core(t *testing.T) *s17Fixture {
	t.Helper()
	clock := portstest.NewFakeClock(time.Now().UTC().Truncate(time.Second).UnixMilli())
	t.Cleanup(db.SetNowFunc(clock.Now))
	c := shadowCore(t, nil)
	d := c.api.relay.deps
	effects := &s17SweepEffects{}
	prompter, ok := d.Prompter.(relaySweepPrompter)
	if !ok {
		t.Fatal("relay sweep prompter is not wired")
	}
	queueable, ok := d.Turns.(relaySweepTurns)
	if !ok {
		t.Fatal("relay sweep turn queue is not wired")
	}
	prompter.next, queueable.next = effects, effects
	d.Prompter, d.Turns, d.Inbox, d.Ledger, d.Policy, d.Clock = prompter, queueable, effects, effects, s17Policy{}, clock
	const seed = `
INSERT INTO projects (id,path,label,host,mode,created_at)
VALUES ('p','/p','p','local','expert','2026-12-01T00:00:00.000Z');
INSERT INTO bots (id,project_id,name,kind,role,track,hook_token,created_at) VALUES
 ('sender','p','sender','claude','specialist','t','test-sender','2026-12-01T00:00:00.000Z'),
 ('manager','p','manager','claude','manager',NULL,'test-manager','2026-12-01T00:00:00.000Z'),
 ('deputy','p','deputy','claude','advisor',NULL,'test-deputy','2026-12-01T00:00:00.000Z');
INSERT INTO conversations (id,bot_id,created_at) VALUES
 ('sender-conv','sender','2026-12-01T00:00:00.000Z'),
 ('manager-conv','manager','2026-12-01T00:00:00.000Z'),
 ('deputy-conv','deputy','2026-12-01T00:00:00.000Z');
INSERT INTO runs (id,bot_id,state,agent_status,herdr_session,started_at) VALUES
 ('sender-run','sender','running','idle','default','2026-12-01T00:00:00.000Z'),
 ('manager-run','manager','running','working','default','2026-12-01T00:00:00.000Z'),
 ('deputy-run','deputy','running','idle','default','2026-12-01T00:00:00.000Z');
`
	l12Exec(t, c, seed)
	return &s17Fixture{core: c, clock: clock, effects: effects}
}

func (f *s17Fixture) request(t *testing.T, id, state, attachments string, attempts int, age time.Duration) {
	t.Helper()
	l12Exec(t, f.core, `INSERT INTO relay_requests (id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,attempts,created_at)
VALUES (?,'sender','manager',?,'please inspect',?,?,?,?)`, id, id, attachments, state, attempts,
		f.clock.Now().Add(-age).Format("2006-01-02T15:04:05.000Z"))
}

func (f *s17Fixture) sweep() {
	f.lcRun.peers.SweepChildDone(context.Background())
}

func (f *s17Fixture) wantNoEffects(t *testing.T) {
	t.Helper()
	if got := f.effects; len(got.prompts)+len(got.turns)+len(got.alerts)+len(got.redirects) != 0 {
		t.Fatalf("unexpected external effects: %+v", got)
	}
	l12Want(t, "turns", l12Rows(t, f.core, "SELECT id FROM turns"))
}

func TestS17UnwiredRelayDeliveryPreservesAttemptsStateAndAlerts(t *testing.T) {
	for _, tc := range []struct {
		name, files string
		apiBot      bool
		attempts    int
		missing     func(*core)
	}{
		{name: "TheFirstTryWaitsForIngest", files: "[]", missing: func(c *core) { c.lcSend.peers.IngestUserPrompt = nil }},
		{name: "TheLastTryWaitsForAttachmentBinding", files: `["a-file"]`, attempts: 3, missing: func(c *core) { c.lcSend.peers.AttachTx = nil }},
		{name: "TheLastTryWaitsForPolicy", files: "[]", attempts: 3, missing: func(c *core) { c.api.relay.deps.Policy = nil }},
		{name: "TheLastTryWaitsForThePrompter", files: "[]", attempts: 3, missing: func(c *core) { c.api.relay.deps.Prompter = nil }},
		{name: "TheLastTryWaitsForAPIBotPorts", files: "[]", attempts: 3, apiBot: true, missing: func(c *core) { c.api.relay.deps.APIBots = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := s17Core(t)
			if tc.apiBot {
				l12Exec(t, f.core, "UPDATE bots SET kind='claude-api' WHERE id='manager'")
			}
			f.request(t, "req", "pending", tc.files, tc.attempts, time.Minute)
			tc.missing(f.core)
			f.sweep()
			l12Want(t, "request", l12Rows(t, f.core, `SELECT state||'/'||attempts||'/'||COALESCE(error,'')||'/'||COALESCE(alerted_at,'') FROM relay_requests WHERE id='req'`),
				"pending/"+strconv.Itoa(tc.attempts)+"//")
			f.wantNoEffects(t)
		})
	}
}

func TestS17AnUnwiredResultNoticePreservesTheAnsweredRequest(t *testing.T) {
	f := s17Core(t)
	f.request(t, "req", "answered", "[]", 3, time.Minute)
	f.lcSend.peers.IngestUserPrompt = nil
	f.sweep()
	l12Want(t, "answered request", l12Rows(t, f.core, `SELECT state||'/'||attempts||'/'||COALESCE(alerted_at,'')||'/'||COALESCE(notice_turn_id,'') FROM relay_requests WHERE id='req'`), "answered/3//")
	f.wantNoEffects(t)
}

func TestS17AnUnwiredDeputyNoticeLeavesTheDigestPending(t *testing.T) {
	f := s17Core(t)
	f.request(t, "req", "answered", "[]", 0, time.Minute)
	l12Exec(t, f.core, "UPDATE runs SET agent_status='idle' WHERE id='manager-run'")
	l12Exec(t, f.core, "UPDATE relay_requests SET state='notified',to_bot_id='deputy',redirected_from='manager' WHERE id='req'")
	f.lcSend.peers.IngestUserPrompt = nil
	f.sweep()
	l12Want(t, "deputy digest", l12Rows(t, f.core, "SELECT state||'/'||attempts||'/'||COALESCE(digest_at,'') FROM relay_requests"), "notified/0/")
	if !slices.Equal(f.effects.digestReads, [][2]string{{"p", "deputy"}}) {
		t.Fatalf("digest reads = %v", f.effects.digestReads)
	}
	f.wantNoEffects(t)
}

func TestS17AWiredSweepRedirectsTheOldRequestToTheIdleDeputy(t *testing.T) {
	f := s17Core(t)
	f.effects.err = &ports.LcError{Kind: ports.LcConflict}
	l12Exec(t, f.core, "UPDATE projects SET deputy_bot_id='deputy',deputy_after_sec=60 WHERE id='p'")
	f.request(t, "old", "pending", "[]", 2, 120*time.Second)
	f.request(t, "young", "pending", "[]", 0, 5*time.Second)
	f.sweep()
	l12Want(t, "relay assignments", l12Rows(t, f.core, `SELECT id||'/'||to_bot_id||'/'||COALESCE(redirected_from,'')||'/'||state||'/'||attempts FROM relay_requests ORDER BY id`),
		"old/deputy/manager/pending/0", "young/manager//pending/0")
	wantPrompts := []s17PromptCall{
		{bot: "manager", text: "please inspect", key: "relay-request:old", from: "sender", auth: "specialist:p"},
		{bot: "manager", text: "please inspect", key: "relay-request:young", from: "sender", auth: "specialist:p"},
	}
	if got := f.effects; !reflect.DeepEqual(got.prompts, wantPrompts) ||
		!slices.Equal(got.redirects, [][5]string{{"p", "manager", "deputy", "old", "please inspect"}}) || len(got.alerts)+len(got.turns) != 0 {
		t.Fatalf("redirect effects = %+v, want prompts %+v and only the old redirect", got, wantPrompts)
	}
}

func TestS17AWiredSweepFailsARefusedDeliveryAndAlertsTheSender(t *testing.T) {
	f := s17Core(t)
	f.effects.err = &ports.LcError{Kind: ports.LcForbidden}
	f.request(t, "req", "pending", "[]", 0, time.Minute)
	f.sweep()
	l12Want(t, "failed request", l12Rows(t, f.core, "SELECT state||'/'||attempts||'/'||error FROM relay_requests WHERE id='req'"), "failed/0/request could not be delivered")
	wantPrompt := []s17PromptCall{{bot: "manager", text: "please inspect", key: "relay-request:req", from: "sender", auth: "specialist:p"}}
	wantAlert := []s17AlertCall{{
		key: "relay_request_undeliverable:req", kind: "ops_alert", bot: "sender",
		payload: map[string]any{"source": "daemon", "reason": "relay_request_undeliverable", "request_id": "req", "subject": "manager"},
	}}
	if got := f.effects; !reflect.DeepEqual(got.prompts, wantPrompt) || !reflect.DeepEqual(got.alerts, wantAlert) || len(got.turns)+len(got.redirects) != 0 {
		t.Fatalf("delivery effects = %+v, want prompt %+v and alert %+v", got, wantPrompt, wantAlert)
	}
	l12Want(t, "turns", l12Rows(t, f.core, "SELECT id FROM turns"))
}
