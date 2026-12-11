package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAUserPromptGoesToTheLifecycleAndAnswersItsOutcome(t *testing.T) {
	e := newEnv(t)
	e.f.out = ports.PromptOut{TurnID: "t1", MessageID: "m1", Delivery: "ok"}
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"hi","client_request_id":" c1 ","attachments":["a1","a2"]}`, asUser),
		http.StatusOK, `{"turn_id":"t1","message_id":"m1","delivery":"ok"}`)
	e.calls(t, "prompt:b:hi:c1:[a1 a2]:false:-")
	if r := e.f.relays[0]; r.From != nil || r.QueueClass != ports.QueueClassUser || r.CacheTTL != nil {
		t.Fatalf("relay = %+v", r)
	}
}

func TestTheFlagsPickTheSameLifecycleEntryAsRust(t *testing.T) {
	e := newEnv(t)
	for _, body := range []string{
		`{"text":"x","client_request_id":"c","queue_if_busy":true}`,
		`{"text":"x","client_request_id":"c","queue_if_busy":true,"send_now":true}`,
		`{"text":"x","client_request_id":"c","start_if_stopped":true,"queue_if_busy":true}`,
		`{"text":"x","client_request_id":"c","start_if_stopped":true,"send_now":true}`,
		`{"text":"x","client_request_id":"c","clear_draft":true,"expect_draft_token":"d","queue_if_busy":true}`,
		`{"client_request_id":"c","submit_draft":true,"expect_draft_token":"d"}`,
	} {
		if w := e.do(http.MethodPost, "/api/bots/b/prompt", body, asUser); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	e.calls(t, strings.Join([]string{
		"queue-if-busy:b:x:c:[]:false:-",
		"queue-if-busy:b:x:c:[]:true:-",
		"starting:b:x:c:[]:true:-",
		"prompt:b:x:c:[]:true:-",
		"prompt:b:x:c:[]:false:d",
		"submit-draft:b::c:[]:false:d",
	}, ","))
}

func TestARequestRustWouldRefuseNeverReachesTheLifecycle(t *testing.T) {
	e := newEnv(t)
	cases := []struct{ path, body, want string }{
		{"/api/bots/b/prompt", `{"text":"x","client_request_id":"a b"}`, `{"error":"bad_request","message":"client_request_id must be 1..=200 chars of [A-Za-z0-9._:-]"}`},
		{"/api/bots/b/prompt", `{"text":"x","client_request_id":"a\nb"}`, `{"error":"bad_request","message":"client_request_id must be 1..=200 chars of [A-Za-z0-9._:-]"}`},
		{"/api/bots/b/prompt", `{"text":"x","client_request_id":"` + strings.Repeat("x", 201) + `"}`, `{"error":"bad_request","message":"client_request_id must be 1..=200 chars of [A-Za-z0-9._:-]"}`},
		{"/api/bots/b/prompt", `{"text":"x","client_request_id":"relay-request:1"}`, `{"error":"bad_request","message":"client_request_id uses a reserved daemon prefix"}`},
		{"/api/bots/b/prompt", `{"text":"x","client_request_id":"relay-result:1"}`, `{"error":"bad_request","message":"client_request_id uses a reserved daemon prefix"}`},
		{"/api/bots/b/prompt", `{"text":"x","client_request_id":"withdrawn:1"}`, `{"error":"bad_request","message":"client_request_id uses a reserved daemon prefix"}`},
		{"/api/bots/b/prompt", `{"text":"x","expect_result":true}`, `{"error":"bad_request","message":"expect_result requires a bot principal"}`},
		{"/api/bots/b/prompt", `{"text":"x","clear_draft":true}`, `{"error":"bad_request","message":"clear_draft / submit_draft need expect_draft_token (the token the 409 showed)"}`},
		{"/api/bots/b/prompt", `{"submit_draft":true,"expect_draft_token":" "}`, `{"error":"bad_request","message":"clear_draft / submit_draft need expect_draft_token (the token the 409 showed)"}`},
		{"/api/bots/b/prompt", `{"submit_draft":true,"expect_draft_token":"d","queue_if_busy":true}`, `{"error":"bad_request","message":"submit_draft sends the composer's draft as it is; it takes no other options"}`},
		{"/api/bots/b/prompt", `{"submit_draft":true,"expect_draft_token":"d","attachments":["a"]}`, `{"error":"bad_request","message":"submit_draft sends the composer's draft as it is; it takes no other options"}`},
		{"/api/bots/oa/prompt", `{"text":"x","attachments":["a"]}`, `{"error":"bad_request","kind":"openai-api","message":"openai-api 不支援附件","reason":"attachments_unsupported_for_kind","sent":false}`},
		{"/api/bots/oa/prompt", `{"text":" /compact now"}`, `{"error":"compact_unsupported","kind":"openai-api","message":"openai-api has no /compact command","sent":false}`},
		{"/api/bots/api/prompt", `{"text":"x","send_now":true}`, `{"error":"bad_request","message":"api_native_prompt_unsupported"}`},
		{"/api/bots/api/prompt", `{"text":"x","queue_if_busy":true}`, `{"error":"bad_request","message":"api_native_prompt_unsupported"}`},
		{"/api/bots/oa/prompt", `{"text":"x","reply_to":"r"}`, `{"error":"bad_request","message":"api_native_prompt_unsupported"}`},
	}
	for _, c := range cases {
		want(t, e.do(http.MethodPost, c.path, c.body, asUser), http.StatusBadRequest, c.want)
	}
	e.calls(t, "")
	if len(e.up.hits) != 0 {
		t.Fatalf("reached Rust: %v", e.up.hits)
	}
}

func TestAnAdvisorAPIBotMayQueueOrStartButAPlainOneMayNot(t *testing.T) {
	e := newEnv(t)
	if w := e.do(http.MethodPost, "/api/bots/adv/prompt", `{"text":"x","client_request_id":"c","queue_if_busy":true}`, asUser); w.Code != http.StatusOK {
		t.Fatalf("advisor = %d %s", w.Code, w.Body)
	}
	e.calls(t, "queue-if-busy:adv:x:c:[]:false:-")
}

func TestCacheTTLIsValidatedAndAPIBotOnly(t *testing.T) {
	e := newEnv(t)
	for _, raw := range []string{"2h", "", "3600", "1H"} {
		want(t, e.do(http.MethodPost, "/api/bots/api/prompt", `{"text":"x","cache_ttl":"`+raw+`"}`, asUser), http.StatusBadRequest,
			`{"allowed":["5m","1h"],"error":"bad_request","reason":"cache_ttl_invalid"}`)
	}
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x","cache_ttl":"1h"}`, asUser), http.StatusBadRequest,
		`{"error":"bad_request","reason":"cache_ttl_api_bot_only"}`)
	want(t, e.do(http.MethodPost, "/api/bots/oa/prompt", `{"text":"x","cache_ttl":"1h"}`, asUser), http.StatusBadRequest,
		`{"error":"bad_request","reason":"cache_ttl_unsupported_for_kind"}`)
	want(t, e.do(http.MethodPost, "/api/bots/gone/prompt", `{"text":"x","cache_ttl":"1h"}`, asUser), http.StatusBadRequest,
		`{"error":"bad_request","reason":"cache_ttl_api_bot_only"}`)
	for raw, secs := range map[string]int64{"5m": 300, "1h": 3600} {
		e.f.relays = nil
		e.do(http.MethodPost, "/api/bots/api/prompt", `{"text":"x","cache_ttl":"`+raw+`"}`, asUser)
		if got := e.f.relays[0].CacheTTL; got == nil || *got != secs {
			t.Fatalf("%s → %v", raw, got)
		}
	}
}

func TestLifecycleRefusalsKeepTheirStatusAndBody(t *testing.T) {
	e := newEnv(t)
	e.f.err = &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "delivery_unprovable", "reason": "prompt_too_long_to_prove", "sent": false}}
	want(t, e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x"}`, asUser), http.StatusUnprocessableEntity,
		`{"error":"delivery_unprovable","reason":"prompt_too_long_to_prove","sent":false}`)
	e.f.err = ports.NewLcConflict("text_mismatch", map[string]any{})
	if w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x"}`, asUser); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"reason":"text_mismatch"`) {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	e.f.err = &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	want(t, e.do(http.MethodPost, "/api/bots/gone/prompt", `{"text":"x"}`, asUser), http.StatusNotFound, `{"error":"not_found","what":"bot"}`)
}

func TestShareReplyVisibleMarksOnlyAShareBotsReply(t *testing.T) {
	e := newEnv(t)
	e.f.out = ports.PromptOut{TurnID: "t", MessageID: "m-share", Delivery: "ok"}
	e.do(http.MethodPost, "/api/bots/share/prompt", `{"text":"x","share_reply_visible":true}`, asUser)
	e.f.out.MessageID = "m-plain"
	e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"x","share_reply_visible":true}`, asUser)
	var got []string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT message_id FROM share_reply_visible")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			got = append(got, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "m-share" {
		t.Fatalf("visible = %v", got)
	}
}

func TestBotRelayAndQuotedPromptsStayWithRust(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		body    string
		headers []string
	}{
		{`{"text":"x"}`, asPlain},
		{`{"text":"x","relay_from":"plain"}`, asUser},
		{`{"text":"x","reply_quote":{"message_id":"m","quote":"q"}}`, asUser},
		{`{"text":"x","attachments":[1]}`, asUser},
		{`{"text":"x","attachments":null}`, asUser},
		{`{"text":null}`, asUser},
		{`{"text":"x","unknown":1}`, asUser},
	} {
		if w := e.do(http.MethodPost, "/api/bots/b/prompt", c.body, c.headers); w.Code != http.StatusTeapot {
			t.Fatalf("%s: %d %s", c.body, w.Code, w.Body)
		}
	}
	e.calls(t, "")
}

func TestTheBotKindReadMatchesTheSchema(t *testing.T) {
	e := newEnv(t)
	kind, role, err := botKindRole(context.Background(), e.store, "adv")
	if err != nil || kind == nil || *kind != "claude-api" || role == nil || *role != "advisor" {
		t.Fatalf("kind=%v role=%v err=%v", kind, role, err)
	}
	if kind, _, err := botKindRole(context.Background(), e.store, "no-such"); err != nil || kind != nil {
		t.Fatalf("missing bot: %v %v", kind, err)
	}
}

func TestABotWithoutAKindIsNeverRefusedForItsKind(t *testing.T) {
	if err := apiKindRefusal(nil, nil, promptIn{}, []string{"a.png"}); err != nil {
		t.Fatal(err)
	}
}
