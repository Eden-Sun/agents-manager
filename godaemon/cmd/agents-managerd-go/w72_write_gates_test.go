package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const w72Seed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('w72-p','/tmp/w72','w72','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('w72-b','w72-p','w72-b','%s','w72-token','t','user');
INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,pane_typed,host,started_at) VALUES('w72-run','w72-b','running','idle','w72-ws','w72-pane','w72-agent','w72',1,'local','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('w72-conv','w72-b','t');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,delivery_verified,prompt_text,created_at) VALUES('w72-turn','w72-conv','w72-run','web','in_flight','ok',1,'hi','t');
INSERT INTO turns(id,conversation_id,origin,status,delivery,prompt_text,created_at) VALUES('w72-queued','w72-conv','web','queued','pending','later','t');
INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('w72-msg','w72-conv','w72-turn','user','hi','web','t'),('w72-later','w72-conv','w72-queued','user','later','web','t'),('w72-answer','w72-conv',NULL,'assistant','hi','hook','2026-12-12T00:00:00.000Z');
`

type w72Env struct {
	*bp1Env
	herdr *portstest.FakeHerdrPort
}

func w72Core(t *testing.T, kind string) *w72Env {
	t.Helper()
	e := &w72Env{bp1Env: bp1Core(t), herdr: portstest.NewFakeHerdrPort(portstest.NewCallLog())}
	apibotExec(t, e.c, fmt.Sprintf(w72Seed, kind))
	host, fence := portstest.NewFakeHostRuntime(portstest.NewCallLog()), ports.HostFence{HostID: "local", Generation: 1}
	host.SetFence("local", fence)
	host.SetBotSession("local", "w72-b", "w72")
	host.SetRunSession("w72-run", "w72")
	host.SetConnected(fence, "w72", true)
	e.herdr.SetScreen("w72-pane", "> \n")
	e.c.rt.HostRuntime, e.c.rt.HerdrPort = host, e.herdr
	return e
}

func (e *w72Env) send(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("X-AM-Token", bp1UIToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func (e *w72Env) typed() (out []string) {
	for _, c := range e.herdr.CallsSnapshot() {
		if !slices.Contains([]string{"pane.read", "pane.read_ansi", "pane.size", "pane.get", "agent.get", "pane.process_info", "pane.shell"}, c.Method) {
			out = append(out, fmt.Sprint(c.Method, c.PaneID, c.Target, c.Text, c.Keys))
		}
	}
	return out
}

func (e *w72Env) rows() string {
	e.t.Helper()
	var out []string
	for _, q := range []string{
		"SELECT COALESCE(group_concat(id||'|'||status||'|'||COALESCE(delivery,'')||'|'||COALESCE(run_id,''),char(10)),'') FROM (SELECT * FROM turns ORDER BY id)",
		"SELECT COALESCE(group_concat(id||'|'||COALESCE(turn_id,'')||'|'||role||'|'||content,char(10)),'') FROM (SELECT * FROM messages ORDER BY id)",
		"SELECT COALESCE(group_concat(id||'|'||state||'|'||COALESCE(ended_at,''),char(10)),'') FROM (SELECT * FROM runs ORDER BY id)",
	} {
		var s sql.NullString
		if err := e.c.conn.QueryRow(q).Scan(&s); err != nil {
			e.t.Fatalf("%s: %v", q, err)
		}
		out = append(out, s.String)
	}
	return strings.Join(out, "\n--\n")
}

func (e *w72Env) absent(dep string) (restore func()) {
	e.t.Helper()
	switch dep {
	case "lcSend":
		old := e.c.lcSend.send
		e.c.lcSend.send = nil
		return func() { e.c.lcSend.send = old }
	case "lcRun":
		old := e.c.lcRun.start
		e.c.lcRun.start = nil
		return func() { e.c.lcRun.start = old }
	case "events.project":
		old := e.c.events.project
		e.c.events.project = nil
		return func() { e.c.events.project = old }
	case "lcRun.auth":
		old := e.c.lcRun.auth.get
		e.c.lcRun.auth.get = nil
		return func() { e.c.lcRun.auth.get = old }
	case "lcRun.launcher":
		old := e.c.lcRun.launcher
		e.c.lcRun.launcher = nil
		return func() { e.c.lcRun.launcher = old }
	}
	var f reflect.Value
	var path string
	if rest, ok := strings.CutPrefix(dep, "lcSend.peers."); ok {
		f, path = reflect.ValueOf(&e.c.lcSend.peers).Elem(), rest
	} else if rest, ok := strings.CutPrefix(dep, "lcRun.peers."); ok {
		f, path = reflect.ValueOf(e.c.lcRun.peers).Elem(), rest
	} else if rest, ok := strings.CutPrefix(dep, "lcRun.launcher."); ok {
		f, path = reflect.ValueOf(e.c.lcRun.launcher).Elem(), rest
	}
	for part := range strings.SplitSeq(path, ".") {
		f = f.FieldByName(part)
	}
	if !f.IsValid() || f.IsNil() {
		e.t.Fatalf("%s is not a wired dependency of the core", dep)
	}
	old := reflect.New(f.Type()).Elem()
	old.Set(f)
	f.SetZero()
	return func() { f.Set(old) }
}

func w72Needs(prefix string, names ...string) (out []string) {
	for _, n := range names {
		out = append(out, prefix+n)
	}
	return out
}

func (e *w72Env) wantRefused(route, method, path, body string, needs []string) {
	e.t.Helper()
	before := e.rows()
	for _, dep := range needs {
		restore := e.absent(dep)
		w := e.send(method, path, body)
		restore()
		v := map[string]any{}
		if strings.HasPrefix(w.Body.String(), "{") {
			v = e.json(w)
		}
		if w.Code != http.StatusServiceUnavailable || v["error"] != "unavailable" || v["reason"] != "not_wired" || v["what"] != dep || v["retryable"] != false {
			e.t.Errorf("%s without %s must be refused as not wired, got %d %s", route, dep, w.Code, w.Body)
		}
		if after := e.rows(); after != before {
			e.t.Errorf("%s without %s changed the stored rows:\n%s\nwas\n%s", route, dep, after, before)
			before = after
		}
		if sent := e.typed(); len(sent) != 0 {
			e.t.Fatalf("%s without %s reached herdr: %v", route, dep, sent)
		}
	}
	if len(e.upstream()) != 0 {
		e.t.Errorf("%s was forwarded: %+v", route, e.upstream())
	}
}

func TestEveryWriteRouteIsRefusedBeforeItWritesWhenOneOfItsDependenciesIsMissing(t *testing.T) {
	cli := map[string][]string{"claude": {"TranscriptRoots"}, "codex": {"CodexHistory"}, "agy": {"RestoreAgyEcho"}, "grok": nil}
	deliver := map[string][]string{
		"claude": {"LocalTranscriptAllowed"},
		"codex":  {"CodexHistory", "CodexHome", "CodexNotices", "ObserveCodexScreen"},
		"agy":    {"LocalTranscriptAllowed", "AgyBusy", "AgyDialog", "AgyImagesBegin", "AgyLastWrite", "CollectHooks"},
		"grok":   {"GrokPretrust"},
	}
	queued := map[string][]string{"claude": {"Observed"}}
	sendNow := map[string][]string{"codex": {"CodexInstantInterrupt"}, "agy": {"AgySendNowSteer"}}
	compact := map[string][]string{"codex": {"Messages", "ArmProgress"}, "agy": {"AgyDialog"}}
	dialog := map[string][]string{"agy": {"AgyDialog"}}
	for _, kind := range []string{"claude", "codex", "agy", "grok"} {
		t.Run(kind, func(t *testing.T) {
			e := w72Core(t, kind)
			send := func(names ...string) []string { return w72Needs("lcSend.peers.", names...) }
			run := func(names ...string) []string { return w72Needs("lcRun.peers.", names...) }
			keys := slices.Concat(run("Messages", "AgyBusy", "RecordDelivery", "CancelAPIErrorNudge"), run(cli[kind]...), []string{"events.project"})
			prompt := slices.Concat([]string{"lcSend", "events.project"}, run("Messages", "AgyBusy", "RecordDelivery", "Idle"), send(deliver[kind]...),
				send("ResumeGate", "Stop", "Messages", "ArmStall", "ArmProgress", "HasHookActivity", "ClearComposerWarning", "DangerousRmNotify", "RunIfCurrent", "IdleWakeLocked", "IngestUserPrompt"))
			starts := slices.Concat([]string{"lcRun", "lcRun.auth", "lcRun.launcher"}, w72Needs("lcRun.launcher.", "Share", "Identities", "Models", "StartupDigest"),
				run("Queue", "Prompt", "Prompts", "Nudger", "WatchPane", "StartHerdr", "StartForkSources", "StartNamingPolicy", "StartIdentities", "StartLauncher",
					"StartFlags", "StartTranscripts", "StartEffects", "StartChildOps", "StartChildSafety", "StartSends", "StartPreflight"))
			const bot, turn = "/api/bots/w72-b/", "/api/turns/"
			for _, r := range []struct {
				name, method, path, body string
				needs                    []string
			}{
				{"stop", "POST", bot + "stop", "", slices.Concat(keys, run("StopPreview", "Reconcile", "Queue"))},
				{"interrupt", "POST", bot + "interrupt", "{}", keys},
				{"abort", "POST", bot + "abort", "", keys},
				{"withdraw", "POST", turn + "w72-queued/withdraw", "", slices.Concat(run("Queue"), send("Messages"))},
				{"abandon", "POST", turn + "w72-turn/abandon", "", slices.Concat(run("Messages", "AgyBusy"), []string{"events.project"})},
				{"prompt", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72"}`, prompt},
				{"queued prompt", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","queue_if_busy":true}`,
					slices.Concat(prompt, send("OwnsBot", "RelayQueueDenial", "Quota.TryLimitHitForBot"), send(queued[kind]...))},
				{"send-now prompt", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","send_now":true}`, slices.Concat(prompt, send(sendNow[kind]...))},
				{"prompt with an attachment", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","attachments":["w72-a"]}`, send("Attachments", "AttachTx")},
				{"prompt quoting a message", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","reply_quote":{"message_id":"w72-answer","quote":"hi"}}`, send("ReplyCompose")},
				{"starting prompt quoting a message", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","start_if_stopped":true,"reply_quote":{"message_id":"w72-answer","quote":"hi"}}`, slices.Concat(send("ReplyCompose"), run("ComposeReply"))},
				{"starting prompt", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","start_if_stopped":true}`, slices.Concat(prompt, starts)},
				{"submitted draft", "POST", bot + "prompt", `{"text":"x","client_request_id":"w72","submit_draft":true,"expect_draft_token":"d"}`, prompt},
				{"composer draft", "GET", bot + "composer-draft", "", slices.Concat([]string{"lcSend"}, send(dialog[kind]...))},
				{"keys", "POST", bot + "keys", `{"keys":["Enter"]}`, []string{"lcSend"}},
				{"text", "POST", bot + "text", `{"text":"hi"}`, []string{"lcSend"}},
				{"recorded text", "POST", bot + "text", `{"text":"hi","record":true}`, slices.Concat([]string{"lcSend"}, send("Messages"))},
				{"compact", "POST", bot + "compact", "", slices.Concat([]string{"lcSend"}, send(compact[kind]...))},
				{"login", "POST", bot + "login", "", []string{"lcSend"}},
				{"low priority", "POST", bot + "low-priority", "", slices.Concat([]string{"lcSend"}, send("Quota.TryLimitHitForBot"))},
			} {
				e.wantRefused(r.name, r.method, r.path, r.body, r.needs)
			}
			if w := e.send("POST", bot+"keys", `{"keys":["Enter"]}`); w.Code != http.StatusOK || len(e.typed()) != 1 {
				t.Errorf("with everything wired the key reaches the pane: %d %s %v", w.Code, w.Body, e.typed())
			}
			before := e.rows()
			if w := e.send("POST", turn+"w72-turn/abandon", ""); w.Code != http.StatusOK || e.rows() == before {
				t.Errorf("with everything wired the turn is abandoned: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestAnAPIBotIsNotStoppedPromptedOrCompactedWithoutItsRuntime(t *testing.T) {
	for _, kind := range []string{"claude-api", "openai-api"} {
		t.Run(kind, func(t *testing.T) {
			e := w72Core(t, kind)
			const bot = "/api/bots/w72-b/"
			stop := []string{"lcRun.peers.Messages", "events.project", "lcRun.peers.StopAPIBots"}
			e.wantRefused("stop", "POST", bot+"stop", "", stop)
			e.wantRefused("interrupt", "POST", bot+"interrupt", "{}", stop)
			e.wantRefused("abort", "POST", bot+"abort", "", stop)
			e.wantRefused("prompt", "POST", bot+"prompt", `{"text":"x","client_request_id":"w72"}`, []string{"lcSend", "lcSend.peers.APINativePromptTTL", "lcSend.peers.IngestUserPrompt"})
			e.wantRefused("compact", "POST", bot+"compact", "", []string{"lcSend", "lcSend.peers.APINativePrompt"})
		})
	}
}
