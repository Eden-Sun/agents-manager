package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (g *rig16) replaySeed() {
	g.apiBotRow("api", false)
	g.exec("UPDATE bots SET effort='high' WHERE id='api'")
	now := db.Now()
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('run','api','running',?)", now)
	g.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('c','api',?)", now)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,prompt_text,created_at) VALUES('done','c','run','web','completed','ok','crid','fixture',?)", now)
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('user-msg','c','done','user','fixture','web',?)", now)
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('reply-msg','c','done','assistant','answer','transcript',?)", now)
}

func TestNativePromptReplayOfACompletedRequestIDChecksEveryRecordedField(t *testing.T) {
	t.Parallel()
	reply := `{"message_id":"m","who":"user","when":"10:00","quote":"q"}`
	other := `{"message_id":"m","who":"user","when":"10:00","quote":"other"}`
	for name, c := range map[string]struct {
		change      []string
		text        string
		reply       *string
		attachments []string
		ok          bool
	}{
		"same request":            {ok: true},
		"same reply":              {change: []string{"UPDATE messages SET reply_quote_json='" + reply + "' WHERE id='user-msg'"}, reply: &reply, ok: true},
		"same attachments":        {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":"a1.png","mime":"image/png","size":10,"path":"/fixture/a1.png"}]' WHERE id='user-msg'`}, attachments: []string{"a1"}, ok: true},
		"attachment only an id":   {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1"}]' WHERE id='user-msg'`}, attachments: []string{"a1"}},
		"attachment name null":    {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":null,"mime":"image/png","size":10,"path":"/fixture/a1.png"}]' WHERE id='user-msg'`}, attachments: []string{"a1"}},
		"attachment no mime":      {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":"a1.png","size":10,"path":"/fixture/a1.png"}]' WHERE id='user-msg'`}, attachments: []string{"a1"}},
		"attachment no size":      {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":"a1.png","mime":"image/png","path":"/fixture/a1.png"}]' WHERE id='user-msg'`}, attachments: []string{"a1"}},
		"attachment no path":      {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":"a1.png","mime":"image/png","size":10}]' WHERE id='user-msg'`}, attachments: []string{"a1"}},
		"attachment size string":  {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":"a1.png","mime":"image/png","size":"10","path":"/fixture/a1.png"}]' WHERE id='user-msg'`}, attachments: []string{"a1"}},
		"different text":          {text: "different"},
		"different prompt text":   {change: []string{"UPDATE turns SET prompt_text='other' WHERE id='done'"}},
		"not a web message":       {change: []string{"UPDATE messages SET source='hook' WHERE id='user-msg'"}},
		"two user rows":           {change: []string{"INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('dup','c','done','user','fixture','web','2026-01-01T00:00:00.000Z')"}},
		"reply missing now":       {change: []string{"UPDATE messages SET reply_quote_json='" + reply + "' WHERE id='user-msg'"}},
		"reply added now":         {reply: &reply},
		"reply differs":           {change: []string{"UPDATE messages SET reply_quote_json='" + reply + "' WHERE id='user-msg'"}, reply: &other},
		"attachments dropped":     {change: []string{`UPDATE messages SET attachments_json='[{"id":"a1","name":"a1.png","mime":"image/png","size":10,"path":"/fixture/a1.png"}]' WHERE id='user-msg'`}},
		"attachments added":       {attachments: []string{"a1"}},
		"delivery not ok":         {change: []string{"UPDATE turns SET delivery='unknown' WHERE id='done'"}},
		"turn not completed":      {change: []string{"DELETE FROM messages", "DELETE FROM turns", "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,prompt_text,created_at) VALUES('done','c','run','web','failed','ok','crid','fixture','2026-01-01T00:00:00.000Z')", "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('user-msg','c','done','user','fixture','web','2026-01-01T00:00:00.000Z')", "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('reply-msg','c','done','assistant','answer','transcript','2026-01-01T00:00:00.000Z')"}},
		"turn without a run":      {change: []string{"UPDATE turns SET run_id=NULL WHERE id='done'"}},
		"run of another bot":      {change: []string{"UPDATE runs SET bot_id='cli' WHERE id='run'"}},
		"no assistant reply":      {change: []string{"DELETE FROM messages WHERE id='reply-msg'"}},
		"assistant not from file": {change: []string{"UPDATE messages SET source='web' WHERE id='reply-msg'"}},
		"assistant incomplete":    {change: []string{"UPDATE messages SET incomplete=1 WHERE id='reply-msg'"}},
		"assistant rewound":       {change: []string{"UPDATE messages SET rewound_at='2026-01-01T00:00:00.000Z' WHERE id='reply-msg'"}},
		"two assistant replies":   {change: []string{"INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('dup2','c','done','assistant','x','transcript','2026-01-01T00:00:00.000Z')"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seedNoAPI16)
			g.replaySeed()
			for _, q := range c.change {
				g.exec(q)
			}
			prov := answers("unused")
			pr := g.prompter(g.ports(prov))
			pr.attach.items = map[string]PromptAttachment{"a1": {ID: "a1", MIME: "image/png", Size: 10}}
			text := "fixture"
			if c.text != "" {
				text = c.text
			}
			out, err := pr.Prompt(context.Background(), "api", text, "crid", 300, c.attachments, c.reply)
			if c.ok {
				if err != nil || out.TurnID != "done" || out.MessageID != "user-msg" || out.Delivery != "ok" {
					t.Fatal(out, err)
				}
			} else if !errors.Is(err, errPromptUnconfirmed) {
				t.Fatal("a replay that does not match the record is unconfirmed", out, err)
			}
			if prov.sends.Load() != 0 || g.count("SELECT count(*) FROM turns") != 1 || pr.published.Load() != 0 {
				t.Fatal("a replay never creates or dispatches a turn")
			}
		})
	}
}

func TestNativePromptPendingLostAckAndAClosingWindowNeverDispatch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"lost ack", "window closes", "window closed before"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seedNoAPI16)
			g.replaySeed()
			prov := answers("unused")
			pr := g.prompter(g.ports(prov))
			switch name {
			case "lost ack":
				pr.lostAck.Store("new", true)
			case "window closes":
				g.arm("api_native_prompt_after_pending_commit", "new", func() { pr.window.held.Store(true) })
			default:
				pr.window.held.Store(true)
			}
			reason := spawnMaintenanceCode
			if name == "lost ack" {
				reason = spawnUndoneCode
			}
			if _, err := pr.send("api", "fixture", "new"); promptRefusal(err) != reason {
				t.Fatal(err)
			}
			want := int64(2)
			if name == "window closed before" {
				want = 1
			}
			if g.count("SELECT count(*) FROM turns") != want || prov.sends.Load() != 0 || g.count("SELECT count(*) FROM turns WHERE status='in_flight'") != 0 || g.rt.ControlCount() != 0 {
				t.Fatal("nothing is dispatched", g.count("SELECT count(*) FROM turns"))
			}
		})
	}
}

func TestPromptResumeErrorMapsModelChangesAndStableReasons(t *testing.T) {
	t.Parallel()
	if got := promptResumeError(errors.New("other")); got != errPromptUnconfirmed {
		t.Fatal(got)
	}
	got := promptResumeError(ResumeProofError{Kind: ResumeModelChanged, From: "a", To: "b"})
	if got.Kind != PromptModelChanged || got.From != "a" || got.To != "b" {
		t.Fatal(got)
	}
	reason, ok := ResumeProofError{Kind: ResumeSessionExpired}.StableReason()
	if got := promptResumeError(ResumeProofError{Kind: ResumeSessionExpired}); !ok || got.Kind != PromptRefused || got.Reason != reason {
		t.Fatal(got)
	}
	if got := promptResumeError(ResumeProofError{Kind: ResumeUnconfirmed}); got != errPromptUnconfirmed {
		t.Fatal(got)
	}
	if got := (&PromptError{Kind: PromptRefused, Reason: "r"}).Error(); got != "r" {
		t.Fatal(got)
	}
	if got := (&PromptError{Kind: PromptModelChanged}).Error(); got != "api_model_changed" {
		t.Fatal(got)
	}
}

func TestNativePromptRefusesAResumeAcrossRunsWithAChangedModel(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.replaySeed()
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('old','api','exited',?)", db.Now())
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','api','old','done',1,0,'{}',?,?,?)", db.Now(), db.Now(), db.IsoIn(3600))
	pr := g.prompter(g.ports(answers("unused")))
	if _, err := pr.send("api", "fixture", "new"); err == nil {
		t.Fatal("an unprovable resume refuses the prompt")
	}
	if g.count("SELECT count(*) FROM turns") != 1 {
		t.Fatal("the refusal rolls back the new turn")
	}
}

func TestFreshTargetIsUnavailableWithoutALiveAPIBotOrRuntime(t *testing.T) {
	t.Parallel()
	if got, _ := (&Native{}).FreshTarget(context.Background(), "b"); got != FreshUnavailable {
		t.Fatal(got)
	}
	g := newRig16(t, seedNoAPI16)
	g.apiBotRow("gone", true)
	for _, bot := range []string{"cli", "missing", "gone"} {
		if got, _ := g.native.FreshTarget(context.Background(), bot); got != FreshUnavailable {
			t.Fatal(bot, got)
		}
	}
	g.apiBotRow("api", false)
	if got, _ := g.native.FreshTarget(context.Background(), "api"); got != FreshNone {
		t.Fatal("a live API bot without a session has nothing to retire", got)
	}
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,generation,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','api',1,'{}',?,?,?)", db.Now(), db.Now(), db.IsoIn(-60))
	if got, _ := g.native.FreshTarget(context.Background(), "api"); got != FreshUnavailable {
		t.Fatal("an expired session is not a fresh target", got)
	}
	g.exec("UPDATE projects SET handed_off_to='elsewhere'")
	g.exec("UPDATE api_bot_sessions SET expires_at=?", db.IsoIn(3600))
	if got, _ := g.native.FreshTarget(context.Background(), "api"); got != FreshUnavailable {
		t.Fatal("a handed-off project is unavailable", got)
	}
}
