package core

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestKeysAreCheckedLikeShellCheckKeysBeforeAnythingIsSent(t *testing.T) {
	e := newEnv(t)
	cases := []struct{ body, want string }{
		{`{"keys":[]}`, `keys must not be empty`},
		{`{"keys":[` + strings.TrimSuffix(strings.Repeat(`"a",`, 65), ",") + `]}`, `too many keys (65, max 64)`},
		{`{"keys":["Enter","a b"]}`, `bad key name \"a b\"`},
		{`{"keys":[""]}`, `bad key name \"\"`},
		{`{"keys":["a\tb"]}`, `bad key name \"a\\tb\"`},
		{`{"keys":["a\u001bb"]}`, `bad key name \"a\\u{1b}b\"`},
		{`{"keys":["` + strings.Repeat("x", 33) + `"]}`, `bad key name \"` + strings.Repeat("x", 33) + `\"`},
		{`{"keys":["中\u3000文"]}`, `bad key name \"中\\u{3000}文\"`},
	}
	for _, c := range cases {
		want(t, e.do(http.MethodPost, "/api/bots/b/keys", c.body, asUser), http.StatusBadRequest, `{"error":"bad_request","message":"`+c.want+`"}`)
	}
	want(t, e.do(http.MethodPost, "/api/bots/b/keys", `{"keys":["Escape","C-c"],"expect_run_id":"r"}`, asUser), http.StatusOK, `{}`)
	e.calls(t, "keys:b:[Escape C-c]:r")
}

func TestTextIsBoundedAndAnswersTheRecordedMessage(t *testing.T) {
	e := newEnv(t)
	want(t, e.do(http.MethodPost, "/api/bots/b/text", `{"text":"`+strings.Repeat("x", maxTextBytes+1)+`"}`, asUser), http.StatusBadRequest,
		`{"error":"bad_request","message":"text is too long (262145 bytes, max 262144)"}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/text", `{"text":"hi"}`, asUser), http.StatusOK, `{}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/text", `{"text":"hi","enter":false,"record":true,"expect_run_id":"r"}`, asUser), http.StatusOK, `{"message_id":"m-rec"}`)
	want(t, e.do(http.MethodPost, "/api/bots/b/text", `{"text":"hi","enter":null,"record":null}`, asUser), http.StatusOK, `{}`)
	e.calls(t, "text:b:2:true:-:false,text:b:2:false:r:true,text:b:2:true:-:false")
}

func TestKeysTextAndDraftAreUserOnlyAndOddBodiesGoToRust(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/bots/agm/keys", `{"keys":["a"]}`},
		{http.MethodPost, "/api/bots/agm/text", `{"text":"a"}`},
		{http.MethodGet, "/api/bots/agm/composer-draft", ``},
	} {
		if w := e.do(c.method, c.path, c.body, asAGM); w.Code != http.StatusForbidden {
			t.Fatalf("%s %s = %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	env422 := func(msg string) string {
		return `{"error":"bad_request","message":"Failed to deserialize the JSON body into the target type: ` + msg + `"}`
	}
	for _, c := range []struct {
		path, body string
		code       int
		want       string
	}{
		{"/api/bots/b/keys", `{}`, http.StatusUnprocessableEntity, env422("missing field `keys` at line 1 column 2")},
		{"/api/bots/b/keys", `{"keys":null}`, http.StatusUnprocessableEntity, env422("keys: invalid type: null, expected a sequence at line 1 column 12")},
		{"/api/bots/b/keys", `{"keys":[1]}`, http.StatusUnprocessableEntity, env422("keys[0]: invalid type: integer `1`, expected a string at line 1 column 10")},
		{"/api/bots/b/keys", `{"keys":["á "]}`, http.StatusBadRequest, `{"error":"bad_request","message":"bad key name \"á \""}`},
		{"/api/bots/b/text", `{"text":"a","enter":1}`, http.StatusUnprocessableEntity, env422("enter: invalid type: integer `1`, expected a boolean at line 1 column 21")},
		{"/api/bots/b/text", `{}`, http.StatusUnprocessableEntity, env422("missing field `text` at line 1 column 2")},
	} {
		before := len(e.up.Seen())
		if w := e.do(http.MethodPost, c.path, c.body, asUser); w.Code != c.code || w.Body.String() != c.want || len(e.up.Seen()) != before {
			t.Fatalf("%s %s = %d %s hits %d, want %d %s", c.path, c.body, w.Code, w.Body, len(e.up.Seen()), c.code, c.want)
		}
	}
	e.calls(t, "")
}

func TestComposerDraftReturnsTheSnapshotOrTheLifecycleRefusal(t *testing.T) {
	e := newEnv(t)
	want(t, e.do(http.MethodGet, "/api/bots/b/composer-draft", "", asUser), http.StatusOK, `{"draft":"hi","token":"tok"}`)
	e.f.err = &ports.LcError{Kind: ports.LcNotFound, Message: "run"}
	want(t, e.do(http.MethodGet, "/api/bots/b/composer-draft", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"run"}`)
	e.calls(t, "draft:b,draft:b")
}
