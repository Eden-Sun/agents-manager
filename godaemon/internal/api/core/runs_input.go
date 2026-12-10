package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const (
	maxTextBytes = 256 * 1024
	maxKeys      = 64
	maxKeyLen    = 32
)

type Typist interface {
	SendKeys(ctx context.Context, bot string, keys []string, expectRunID *string) error
	SendTextRecorded(ctx context.Context, bot, text string, enter bool, expectRunID *string, record bool) (*db.Message, error)
}

type DraftReader interface {
	ComposerDraft(ctx context.Context, bot string) (map[string]any, error)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/keys", Group, deps.UserOnly, ready(keysBot))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/text", Group, deps.UserOnly, ready(textBot))
	deps.RouteGroup("/api/bots/{id}/composer-draft", Group, deps.UserOnly, ready(composerDraft))
}

func rustDebug(s string) (string, bool) {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == 0:
			b.WriteString(`\0`)
		case r < 0x20 || (r >= 0x7f && r <= 0x9f) || (r != ' ' && unicode.Is(unicode.Zs, r)):
			fmt.Fprintf(&b, `\u{%x}`, r)
		case r < 0x7f:
			b.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r):
			b.WriteRune(r)
		default:
			return "", false
		}
	}
	b.WriteByte('"')
	return b.String(), true
}

func checkKeys(keys []string) (bool, error) {
	if len(keys) == 0 {
		return true, bad("keys must not be empty")
	}
	if len(keys) > maxKeys {
		return true, bad(fmt.Sprintf("too many keys (%d, max %d)", len(keys), maxKeys))
	}
	for _, k := range keys {
		badKey := k == "" || utf8.RuneCountInString(k) > maxKeyLen
		for _, c := range k {
			badKey = badKey || unicode.IsControl(c) || unicode.IsSpace(c)
		}
		if badKey {
			shown, ok := rustDebug(k)
			if !ok {
				return false, nil
			}
			return true, bad("bad key name " + shown)
		}
	}
	return true, nil
}

func keysBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var raw json.RawMessage
	var expect *string
	if !axumjson.Decode(r, map[string]axumjson.Field{"keys": {Dst: &raw, Required: true}, "expect_run_id": {Dst: &expect}}) {
		deps.Proxy(w, r)
		return
	}
	keys, ok := stringList(raw)
	if !ok || raw == nil || string(raw) == "null" {
		deps.Proxy(w, r)
		return
	}
	ok, refusal := checkKeys(keys)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	if refusal != nil {
		writeTurnErr(w, refusal)
		return
	}
	if err := rt.Typist.SendKeys(r.Context(), r.PathValue("id"), keys, expect); err != nil {
		writeTurnErr(w, err)
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{})
}

func textBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var text string
	var enter, record json.RawMessage
	var expect *string
	if !axumjson.Decode(r, map[string]axumjson.Field{
		"text": {Dst: &text, Required: true}, "enter": {Dst: &enter}, "expect_run_id": {Dst: &expect}, "record": {Dst: &record},
	}) {
		deps.Proxy(w, r)
		return
	}
	enterOn, ok1 := optionalBool(enter, true)
	recordOn, ok2 := optionalBool(record, false)
	if !ok1 || !ok2 {
		deps.Proxy(w, r)
		return
	}
	if len(text) > maxTextBytes {
		writeTurnErr(w, bad(fmt.Sprintf("text is too long (%d bytes, max %d)", len(text), maxTextBytes)))
		return
	}
	m, err := rt.Typist.SendTextRecorded(r.Context(), r.PathValue("id"), text, enterOn, expect, recordOn)
	if err != nil {
		writeTurnErr(w, err)
		return
	}
	if !recordOn {
		apierr.JSON(w, http.StatusOK, map[string]any{})
		return
	}
	var id any
	if m != nil {
		id = m.ID
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"message_id": id})
}

func optionalBool(raw json.RawMessage, def bool) (bool, bool) {
	switch string(raw) {
	case "", "null":
		return def, true
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

func composerDraft(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	out, err := rt.Draft.ComposerDraft(r.Context(), r.PathValue("id"))
	if err != nil {
		writeTurnErr(w, err)
		return
	}
	apierr.JSON(w, http.StatusOK, out)
}
