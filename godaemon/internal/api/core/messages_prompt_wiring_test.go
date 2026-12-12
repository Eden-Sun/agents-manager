package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

var _ ClusterClaimer = (*expertcluster.Deps)(nil)

type inboxIntercept struct{ e *env }

func (i inboxIntercept) Intercept(ctx context.Context, in responder.Incoming) (map[string]any, error) {
	return responder.Intercept(ctx, i.e.store, func(string, map[string]any) {}, in)
}

func (e *env) rewire(t *testing.T, change func(*Runtime)) {
	t.Helper()
	rt := *runtime.Load()
	change(&rt)
	runtime.Store(&rt)
}

func (e *env) nothingWritten(t *testing.T) {
	t.Helper()
	if turns, messages, requests := e.count(t, "SELECT COUNT(*) FROM turns WHERE id<>'t1'"), e.count(t, "SELECT COUNT(*) FROM messages"), e.count(t, "SELECT COUNT(*) FROM relay_requests"); turns+messages+requests != 0 {
		t.Fatalf("turns %d messages %d relay_requests %d", turns, messages, requests)
	}
}

func TestEachMissingPortForwardsBotAndRelayPathsToRustOnly(t *testing.T) {
	for _, c := range []struct {
		what string
		drop func(*Runtime)
	}{
		{"relay policy", func(rt *Runtime) { rt.Policy = nil }},
		{"expert cluster", func(rt *Runtime) { rt.Cluster = nil }},
		{"member starter", func(rt *Runtime) { rt.Starter = nil }},
		{"cluster claims", func(rt *Runtime) { rt.Claims = nil }},
		{"relay interceptor", func(rt *Runtime) { rt.Intercept = nil }},
		{"relay requests", func(rt *Runtime) { rt.Requests = nil }},
		{"api total cap", func(rt *Runtime) { rt.APICap = nil }},
		{"api native start", func(rt *Runtime) { rt.APIStart = nil }},
		{"api native prompt", func(rt *Runtime) { rt.APIPrompt = nil }},
	} {
		t.Run(c.what, func(t *testing.T) {
			e := promptEnv(t)
			e.rewire(t, c.drop)
			signed, signedAs := relayed("alfa", asAlfa, "w-signed", "")
			claimed, claimedAs := relayed("alfa", asUser, "w-claimed", "")
			for _, r := range []struct {
				body string
				as   []string
			}{
				{`{"text":"x","client_request_id":"w-bot"}`, asAlfa},
				{`{"text":"x","client_request_id":"w-expect","expect_result":true}`, asAlfa},
				{signed, signedAs},
			} {
				before := len(e.up.hits)
				if w := e.do(http.MethodPost, "/api/bots/b/prompt", r.body, r.as); w.Code != http.StatusTeapot || len(e.up.hits) != before+1 {
					t.Fatalf("%s: %d %s hits %v", r.body, w.Code, w.Body, e.up.hits)
				}
			}
			if w := e.do(http.MethodPost, "/api/bots/b/prompt", claimed, claimedAs); w.Code != http.StatusForbidden || reasonOf(t, w.Body.String()) != "relay_from_token_required" {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			e.calls(t, "")
			e.nothingWritten(t)
			want(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x","client_request_id":"w-user","relay_from":" "}`, asUser), http.StatusOK, `{"turn_id":"t1","message_id":"m1","delivery":"ok"}`)
			e.calls(t, "prompt:b:x:w-user:[]:false:-")
		})
	}
}

func TestTheUserPathNeedsNoneOfTheBotPorts(t *testing.T) {
	e := promptEnv(t)
	e.rewire(t, func(rt *Runtime) { rt.BotPromptPorts, rt.Policy, rt.Cluster = BotPromptPorts{}, nil, nil })
	for _, extra := range []string{"", `,"queue_if_busy":true`, `,"start_if_stopped":true`, `,"send_now":true`, `,"submit_draft":true,"expect_draft_token":"d"`} {
		if w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x"`+extra+`}`, asUser); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", extra, w.Code, w.Body)
		}
	}
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x","expect_result":true}`, asUser), http.StatusBadRequest, `{"error":"bad_request","message":"expect_result requires a bot principal"}`)
}

func TestChildCredentialsAreForwardedWholeToRust(t *testing.T) {
	e := promptEnv(t)
	for _, as := range [][]string{
		{"X-AM-Child-Token", "child-token"},
		{"X-AM-Child-Token", ""},
		{"X-AM-Child-Token", "child-token", "X-AM-Bot-Id", "alfa", "X-AM-Bot-Token", alfaToken},
		{"X-AM-Child-Token", "child-token", "X-AM-Token", testUIToken},
	} {
		for _, body := range []string{`{"text":"x"}`, `{"text":"x","relay_from":"alfa"}`, `{"text":"x","client_request_id":"kid","expect_result":true}`} {
			before := len(e.up.hits)
			if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, as); w.Code != http.StatusTeapot || len(e.up.hits) != before+1 {
				t.Fatalf("%v %s: %d %s hits %v", as, body, w.Code, w.Body, e.up.hits)
			}
		}
	}
	e.calls(t, "")
	e.nothingWritten(t)
}

func TestRequestsToAGMAreQueuedOnlyWhenSigned(t *testing.T) {
	e := promptEnv(t)
	e.rewire(t, func(rt *Runtime) { rt.Intercept = inboxIntercept{e} })
	send := func(as []string, crid string) (int, string) {
		body, h := relayed("alfa", as, crid, "")
		w := e.do(http.MethodPost, "/api/bots/agm/prompt", body, h)
		return w.Code, w.Body.String()
	}
	if code, body := send(asBravo, "agm-mismatch"); code != http.StatusForbidden || !strings.Contains(body, "relay_from_mismatch") {
		t.Fatal(code, body)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM supervisor_inbox"); n != 0 {
		t.Fatal(n)
	}
	if code, body := send(asAlfa, "agm-signed"); code != http.StatusAccepted {
		t.Fatal(code, body)
	}
	if code, body := send(asUser, "agm-unsigned"); code != http.StatusForbidden || !strings.Contains(body, "relay_from_token_required") {
		t.Fatal(code, body)
	}
	if all, verified := e.count(t, "SELECT COUNT(*) FROM supervisor_inbox"), e.count(t, "SELECT COUNT(*) FROM supervisor_inbox WHERE json_extract(payload_json,'$.sender_verified')=1"); all != 1 || verified != 1 {
		t.Fatal(all, verified)
	}
	e.calls(t, "")
	e.nothingWritten(t)
}
