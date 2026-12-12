package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type s11Fake struct {
	calls    []string
	err      error
	login    prompt.LoginOut
	out      ports.PromptOut
	noClient bool
	readErr  error
	sizeErr  error
	noSize   bool
}

func (f *s11Fake) SkipRoute(_ context.Context, bot string, skip bool) (bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("skip:%s:%v", bot, skip))
	return skip, f.err
}

func (f *s11Fake) Compact(_ context.Context, bot string, expected *string) (prompt.LoginOut, error) {
	f.calls = append(f.calls, "compact:"+bot+":"+orDash(expected))
	return f.login, f.err
}

func (f *s11Fake) Accept(_ context.Context, bot, text string, expect *string, crid string) (ports.PromptOut, error) {
	f.calls = append(f.calls, "accept:"+bot+":"+text+":"+orDash(expect)+":"+crid)
	return f.out, f.err
}

func (f *s11Fake) ClientForRun(_ context.Context, run db.Run) (TerminalClient, bool) {
	f.calls = append(f.calls, "client:"+run.ID)
	if f.noClient {
		return nil, false
	}
	return f, true
}

func (f *s11Fake) PaneRead(pane, source string, lines uint32) (herdr.PaneRead, error) {
	return f.read("text", pane, source, lines)
}

func (f *s11Fake) PaneReadANSI(pane, source string, lines uint32) (herdr.PaneRead, error) {
	return f.read("ansi", pane, source, lines)
}

func (f *s11Fake) read(format, pane, source string, lines uint32) (herdr.PaneRead, error) {
	f.calls = append(f.calls, fmt.Sprintf("read:%s:%s:%s:%d", format, pane, source, lines))
	return herdr.PaneRead{PaneID: pane, Source: source + "!", Format: format, Text: "hi", Revision: 7, Truncated: true}, f.readErr
}

func (f *s11Fake) PaneSize(pane string) (herdr.LayoutPane, bool, error) {
	f.calls = append(f.calls, "size:"+pane)
	if f.noSize {
		return herdr.LayoutPane{}, false, f.sizeErr
	}
	return herdr.LayoutPane{PaneID: pane, Width: 120, Height: 40}, true, f.sizeErr
}

func orDash(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func s11Env(t *testing.T) (*env, *s11Fake) {
	t.Helper()
	e := newEnv(t)
	f := &s11Fake{}
	rt := *runtime.Load()
	rt.KeepWarm, rt.Compact, rt.Suggest, rt.Terminal = f, f, f, f
	runtime.Store(&rt)
	return e, f
}

func unwire(t *testing.T, edit func(*Runtime)) {
	t.Helper()
	rt := *runtime.Load()
	edit(&rt)
	runtime.Store(&rt)
}

func (f *s11Fake) wantCalls(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(f.calls, ","); got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	f.calls = nil
}

func (e *env) wantProxied(t *testing.T, n int) {
	t.Helper()
	if len(e.up.hits) != n {
		t.Fatalf("reached Rust %d times, want %d: %v", len(e.up.hits), n, e.up.hits)
	}
}

func notWiredBody(what string) string {
	return `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"` + what + `"}`
}

func TestKeepWarmSkipAnswersTheSkipLikeRust(t *testing.T) {
	e, f := s11Env(t)
	want(t, e.do(http.MethodPost, "/api/bots/b/keep-warm/skip", `{"skip":true}`, asUser), http.StatusOK, `{"keep_warm_skip":true}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/keep-warm/skip", `{"skip":false}`, asUser), http.StatusOK, `{"keep_warm_skip":false}`)
	f.wantCalls(t, "skip:b:true,skip:b:false")
	f.err = &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "not_primary", "message": "keep-warm only applies to a primary claude bot"}}
	want(t, e.do(http.MethodPost, "/api/bots/b/keep-warm/skip", `{"skip":true}`, asUser), http.StatusBadRequest,
		`{"error":"not_primary","message":"keep-warm only applies to a primary claude bot"}`)
	f.err = &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	want(t, e.do(http.MethodPost, "/api/bots/nope/keep-warm/skip", `{"skip":true}`, asUser), http.StatusNotFound, `{"error":"not_found","what":"bot"}`)
	f.wantCalls(t, "skip:b:true,skip:nope:true")
	e.wantProxied(t, 0)
}

func TestKeepWarmSkipRejectsInvalidBodiesLikeRust(t *testing.T) {
	e, f := s11Env(t)
	cases := []struct {
		body string
		code int
		want string
	}{
		{`{}`, http.StatusUnprocessableEntity, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: missing field ` + "`skip`" + ` at line 1 column 2"}`},
		{`{"skip":"yes"}`, http.StatusUnprocessableEntity, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: skip: invalid type: string \"yes\", expected a boolean at line 1 column 13"}`},
		{`{"skip":null}`, http.StatusUnprocessableEntity, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: skip: invalid type: null, expected a boolean at line 1 column 12"}`},
		{`{"skip":true`, http.StatusBadRequest, `{"error":"bad_request","message":"Failed to parse the request body as JSON: EOF while parsing an object at line 1 column 12"}`},
		{"", http.StatusUnsupportedMediaType, `{"error":"bad_request","message":"Expected request with ` + "`Content-Type: application/json`" + `"}`},
	}
	for _, c := range cases {
		want(t, e.do(http.MethodPost, "/api/bots/b/keep-warm/skip", c.body, asUser), c.code, c.want)
	}
	want(t, e.do(http.MethodPost, "/api/bots/b/keep-warm/skip", `[true]`, asUser), http.StatusOK, `{"keep_warm_skip":true}`)
	f.wantCalls(t, "skip:b:true")
	e.wantProxied(t, 0)
}

func TestCompactSendsWithoutAnExpectedRunLikeRust(t *testing.T) {
	e, f := s11Env(t)
	f.login = prompt.LoginOut{RunID: "r1", Kind: "claude", Command: "/compact"}
	want(t, e.do(http.MethodPost, "/api/bots/b/compact", "", asUser), http.StatusOK, `{"run_id":"r1","kind":"claude","command":"/compact"}`)
	f.err = ports.NewLcConflict("busy", map[string]any{"run_id": "r1"})
	w := e.do(http.MethodPost, "/api/bots/b/compact", "", asUser)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"busy"`) {
		t.Fatalf("conflict: %d %s", w.Code, w.Body)
	}
	f.wantCalls(t, "compact:b:-,compact:b:-")
	e.wantProxied(t, 0)
}

func TestCompactAndKeepWarmAreForTheUserAndAGMOnly(t *testing.T) {
	e, f := s11Env(t)
	for _, c := range []struct{ path, body string }{{"/compact", ""}, {"/keep-warm/skip", `{"skip":true}`}} {
		if w := e.do(http.MethodPost, "/api/bots/b"+c.path, c.body, asPlain); w.Code != http.StatusForbidden {
			t.Fatalf("plain on another bot %s: %d %s", c.path, w.Code, w.Body)
		}
		want(t, e.do(http.MethodPost, "/api/bots/plain"+c.path, c.body, asPlain), http.StatusForbidden, `{"error":"forbidden","reason":"user_only"}`)
		if w := e.do(http.MethodPost, "/api/bots/agm"+c.path, c.body, asAGM); w.Code != http.StatusOK {
			t.Fatalf("agm %s: %d %s", c.path, w.Code, w.Body)
		}
	}
	f.wantCalls(t, "compact:agm:-,skip:agm:true")
}

func TestAcceptSuggestionPassesTheSentenceRunAndRequestID(t *testing.T) {
	e, f := s11Env(t)
	f.out = ports.PromptOut{TurnID: "t1", MessageID: "m1", Delivery: "sent"}
	want(t, e.do(http.MethodPost, "/api/bots/b/suggestion/accept", `{"suggestion":"run tests","expect_run_id":"r1","client_request_id":"  c1  "}`, asUser),
		http.StatusOK, `{"turn_id":"t1","message_id":"m1","delivery":"sent"}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/suggestion/accept", `{"suggestion":"x","expect_run_id":null,"client_request_id":"a.b_c:d-1"}`, asUser),
		http.StatusOK, `{"turn_id":"t1","message_id":"m1","delivery":"sent"}`)
	f.wantCalls(t, "accept:b:run tests:r1:c1,accept:b:x:-:a.b_c:d-1")
	for _, body := range []string{`{"suggestion":"x"}`, `{"suggestion":"x","client_request_id":"   "}`, `{"suggestion":"x","client_request_id":null}`} {
		e.do(http.MethodPost, "/api/bots/b/suggestion/accept", body, asUser)
		if len(f.calls) != 1 {
			t.Fatalf("%s: %v", body, f.calls)
		}
		crid := f.calls[0][strings.LastIndex(f.calls[0], ":")+1:]
		if len(crid) != 26 || crid == strings.Repeat("0", 26) {
			t.Fatalf("%s: an absent or blank request id becomes a fresh ULID, got %q", body, crid)
		}
		f.calls = nil
	}
	e.wantProxied(t, 0)
}

func TestAcceptSuggestionRefusesABadRequestIDBeforeTouchingThePane(t *testing.T) {
	e, f := s11Env(t)
	for _, crid := range []string{"has space", "bad!", strings.Repeat("a", 201), "中文"} {
		want(t, e.do(http.MethodPost, "/api/bots/b/suggestion/accept", `{"suggestion":"x","client_request_id":"`+crid+`"}`, asUser),
			http.StatusBadRequest, `{"error":"bad_request","message":"client_request_id must be 1..=200 chars of [A-Za-z0-9._:-]"}`)
	}
	want(t, e.do(http.MethodPost, "/api/bots/b/suggestion/accept", `{"suggestion":"x","client_request_id":"`+strings.Repeat("a", 200)+`"}`, asUser),
		http.StatusOK, `{"turn_id":"","message_id":"","delivery":""}`)
	f.wantCalls(t, "accept:b:x:-:"+strings.Repeat("a", 200))
	unwire(t, func(rt *Runtime) { rt.Suggest = nil })
	want(t, e.do(http.MethodPost, "/api/bots/b/suggestion/accept", `{"suggestion":"x","client_request_id":"bad!"}`, asUser),
		http.StatusBadRequest, `{"error":"bad_request","message":"client_request_id must be 1..=200 chars of [A-Za-z0-9._:-]"}`)
}

func TestAcceptSuggestionIsUserOnlyAndRejectsInvalidBodiesLikeRust(t *testing.T) {
	e, f := s11Env(t)
	body := `{"suggestion":"test","expect_run_id":"r1","client_request_id":"c1"}`
	for _, who := range [][]string{asPlain, asAGM} {
		if w := e.do(http.MethodPost, "/api/bots/plain/suggestion/accept", body, who); w.Code != http.StatusForbidden {
			t.Fatalf("%v: %d %s", who, w.Code, w.Body)
		}
	}
	cases := []struct{ body, want string }{
		{`{}`, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: missing field ` + "`suggestion`" + ` at line 1 column 2"}`},
		{`{"suggestion":null}`, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: suggestion: invalid type: null, expected a string at line 1 column 18"}`},
		{`{"suggestion":1}`, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: suggestion: invalid type: integer ` + "`1`" + `, expected a string at line 1 column 15"}`},
		{`{"suggestion":"x","expect_run_id":2}`, `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: expect_run_id: invalid type: integer ` + "`2`" + `, expected a string at line 1 column 35"}`},
	}
	for _, c := range cases {
		want(t, e.do(http.MethodPost, "/api/bots/b/suggestion/accept", c.body, asUser), http.StatusUnprocessableEntity, c.want)
	}
	f.wantCalls(t, "")
	e.wantProxied(t, 0)
}

func TestTheSlashRoutesAnswerNotWiredUntilAssembled(t *testing.T) {
	e, _ := s11Env(t)
	unwire(t, func(rt *Runtime) { rt.KeepWarm, rt.Compact, rt.Suggest, rt.Terminal = nil, nil, nil, nil })
	for _, c := range []struct{ method, path, body, what string }{
		{http.MethodPost, "/api/bots/b/keep-warm/skip", `{"skip":true}`, "keep_warm"},
		{http.MethodPost, "/api/bots/b/compact", "", "compact"},
		{http.MethodPost, "/api/bots/b/suggestion/accept", `{"suggestion":"x"}`, "suggestion_accept"},
		{http.MethodGet, "/api/bots/b/terminal", "", "terminal"},
	} {
		w := e.do(c.method, c.path, c.body, asUser)
		want(t, w, http.StatusServiceUnavailable, notWiredBody(c.what))
		if w.Header().Get("Retry-After") != "10" {
			t.Fatalf("%s Retry-After = %q", c.path, w.Header().Get("Retry-After"))
		}
	}
	e.wantProxied(t, 0)
}

func terminalEnv(t *testing.T) (*env, *s11Fake) {
	t.Helper()
	e, f := s11Env(t)
	e.exec(t, "INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at) VALUES ('rb','b','running','working','w1-3',?)", db.Now())
	return e, f
}

const terminalText = `{"agent_status":"working","bot_id":"b","columns":120,"pane_id":"w1-3","revision":7,"rows":40,"run_id":"rb","source":"%s!","text":"hi","truncated":true}`

func TestGetTerminalReadsThePaneLikeRust(t *testing.T) {
	e, f := terminalEnv(t)
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal", "", asUser), http.StatusOK, fmt.Sprintf(terminalText, "visible"))
	f.wantCalls(t, "client:rb,read:text:w1-3:visible:200,size:w1-3")
	for _, source := range []string{"visible", "recent", "recent_unwrapped"} {
		want(t, e.do(http.MethodGet, "/api/bots/b/terminal?format=ansi&source="+source, "", asUser), http.StatusOK,
			`{"agent_status":"working","bot_id":"b","columns":120,"format":"ansi","pane_id":"w1-3","revision":7,"rows":40,"run_id":"rb","source":"`+source+`!","text":"hi","truncated":true}`)
		f.wantCalls(t, "client:rb,read:ansi:w1-3:"+source+":200,size:w1-3")
	}
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?source=detection&format=text", "", asUser), http.StatusOK, fmt.Sprintf(terminalText, "detection"))
	f.wantCalls(t, "client:rb,read:text:w1-3:detection:200,size:w1-3")
	e.wantProxied(t, 0)
}

func TestGetTerminalClampsLinesAndKeepsTheLastRepeatedParameter(t *testing.T) {
	e, f := terminalEnv(t)
	for q, lines := range map[string]string{
		"lines=0": "1", "lines=1": "1", "lines=2000": "2000", "lines=2001": "2000", "lines=4294967295": "2000",
		"lines=4294967296": "200", "lines=-1": "200", "lines=abc": "200", "lines=": "200", "lines=%2B7": "7", "lines=%2B%2B7": "200",
		"lines=1.5": "200", "lines=7&lines=9": "9", "lines=%20 7": "200",
	} {
		if w := e.do(http.MethodGet, "/api/bots/b/terminal?"+strings.ReplaceAll(q, " ", "%20"), "", asUser); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
		f.wantCalls(t, "client:rb,read:text:w1-3:visible:"+lines+",size:w1-3")
	}
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?source=bogus&source=recent", "", asUser), http.StatusOK, fmt.Sprintf(terminalText, "recent"))
	f.wantCalls(t, "client:rb,read:text:w1-3:recent:200,size:w1-3")
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?format=ansi&format=html", "", asUser), http.StatusBadRequest, `{"error":"bad_request","message":"bad format"}`)
	f.wantCalls(t, "")
}

func TestGetTerminalRefusesBadParametersBeforeReachingHerdr(t *testing.T) {
	e, f := terminalEnv(t)
	for q, msg := range map[string]string{
		"source=bogus": "bad source", "source=": "bad source", "source=Visible": "bad source",
		"format=html": "bad format", "format=": "bad format", "format=ANSI": "bad format",
		"format=ansi&source=detection": ansiDetectionRefusal,
	} {
		want(t, e.do(http.MethodGet, "/api/bots/b/terminal?"+q, "", asUser), http.StatusBadRequest, `{"error":"bad_request","message":"`+msg+`"}`)
	}
	f.wantCalls(t, "")
	e.wantProxied(t, 0)
}

func TestGetTerminalErrorsFollowRustsOrder(t *testing.T) {
	e, f := s11Env(t)
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?source=bogus", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"run"}`)
	e.exec(t, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('rb','b','running','idle',?)", db.Now())
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?source=bogus", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"pane"}`)
	e.exec(t, "UPDATE runs SET pane_id = '' WHERE id = 'rb'")
	if w := e.do(http.MethodGet, "/api/bots/b/terminal", "", asUser); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pane_id":""`) {
		t.Fatalf("an empty pane id is still a pane in Rust: %d %s", w.Code, w.Body)
	}
	f.wantCalls(t, "client:rb,read:text::visible:200,size:")
	f.noClient = true
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal", "", asUser), http.StatusBadGateway, "{\"error\":\"upstream\",\"message\":\"no Herdr session is available for run `rb`\"}")
	f.wantCalls(t, "client:rb")
	f.noClient, f.readErr = false, errors.New("pane gone")
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal", "", asUser), http.StatusBadGateway, `{"error":"upstream","message":"pane gone"}`)
	f.wantCalls(t, "client:rb,read:text::visible:200")
	e.wantProxied(t, 0)
}

func TestGetTerminalLeavesTheSizeNullWhenHerdrCannotSay(t *testing.T) {
	e, f := terminalEnv(t)
	nulls := `{"agent_status":"working","bot_id":"b","columns":null,"pane_id":"w1-3","revision":7,"rows":null,"run_id":"rb","source":"visible!","text":"hi","truncated":true}`
	f.noSize = true
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal", "", asUser), http.StatusOK, nulls)
	f.noSize, f.sizeErr = false, errors.New("layout failed")
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal", "", asUser), http.StatusOK, nulls)
}

func TestGetTerminalMatchesRustOnInvalidQueryParameters(t *testing.T) {
	e, f := terminalEnv(t)
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?source=%zz", "", asUser), http.StatusBadRequest, `{"error":"bad_request","message":"bad source"}`)
	want(t, e.do(http.MethodGet, "/api/bots/b/terminal?a;b=1", "", asUser), http.StatusOK, `{"agent_status":"working","bot_id":"b","columns":120,"pane_id":"w1-3","revision":7,"rows":40,"run_id":"rb","source":"visible!","text":"hi","truncated":true}`)
	f.wantCalls(t, "client:rb,read:text:w1-3:visible:200,size:w1-3")
	e.wantProxied(t, 0)
}

func TestGetTerminalIsScopedToTheCallingBot(t *testing.T) {
	e, f := terminalEnv(t)
	e.exec(t, "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,managed_by) VALUES ('plain','p','plain','claude','tok-plain','t','user')")
	e.exec(t, "INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at) VALUES ('rp','plain','running','idle','w1-9',?)", db.Now())
	if w := e.do(http.MethodGet, "/api/bots/plain/terminal", "", asPlain); w.Code != http.StatusOK {
		t.Fatalf("own terminal: %d %s", w.Code, w.Body)
	}
	if w := e.do(http.MethodGet, "/api/bots/b/terminal", "", asPlain); w.Code != http.StatusForbidden {
		t.Fatalf("another bot's terminal: %d %s", w.Code, w.Body)
	}
	f.wantCalls(t, "client:rp,read:text:w1-9:visible:200,size:w1-9")
}

func TestS11HandlersMatchRustsSource(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`.route("/bots/{id}/keep-warm/skip", post(keep_warm_skip_bot))`,
		`.route("/bots/{id}/compact", post(compact_bot))`,
		`.route("/bots/{id}/suggestion/accept", post(accept_suggestion))`,
		`.route("/bots/{id}/terminal", get(get_terminal))`,
		`Ok(Json(json!({"keep_warm_skip": skip})).into_response())`,
		`let out = lifecycle::compact(&app, &id, None).await?;`,
		`require_user(&principal)?;`,
		`Some(c) => crate::request_id::validate("client_request_id", c)?,`,
		`None => db::ulid(),`,
		`let run = db::active_run(&app.db, &id).await.map_err(any_err)?.ok_or_else(|| LcError::NotFound("run".into()))?;`,
		`let pane = run.pane_id.clone().ok_or_else(|| LcError::NotFound("pane".into()))?;`,
		`if !["visible", "recent", "recent_unwrapped", "detection"].contains(&source.as_str()) {`,
		`let lines: u32 = q.get("lines").and_then(|s| s.parse().ok()).unwrap_or(200).clamp(1, 2000);`,
		`None | Some("text") => false,`,
		`return Err(LcError::Bad("` + ansiDetectionRefusal + `".into()));`,
		".ok_or_else(|| LcError::Upstream(format!(\"no Herdr session is available for run `{}`\", run.id)))?;",
		`"agent_status": run.agent_status,`,
		`body["format"] = json!("ansi");`,
	} {
		if !strings.Contains(string(src), s) {
			t.Fatalf("api.rs no longer has %q", s)
		}
	}
}
