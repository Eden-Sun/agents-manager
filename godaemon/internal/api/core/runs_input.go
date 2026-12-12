package core

import (
	"context"
	"fmt"
	"net/http"
	"unicode"
	"unicode/utf8"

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

func checkKeys(keys []string) error {
	if len(keys) == 0 {
		return bad("keys must not be empty")
	}
	if len(keys) > maxKeys {
		return bad(fmt.Sprintf("too many keys (%d, max %d)", len(keys), maxKeys))
	}
	for _, k := range keys {
		badKey := k == "" || utf8.RuneCountInString(k) > maxKeyLen
		for _, c := range k {
			badKey = badKey || unicode.IsControl(c) || unicode.IsSpace(c)
		}
		if badKey {
			return bad("bad key name " + axumjson.RustDebug(k))
		}
	}
	return nil
}

func keysBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var b struct {
		_           struct{} `serde:"KeysIn"`
		Keys        []string `json:"keys"`
		ExpectRunID *string  `json:"expect_run_id"`
	}
	if !decodeJSON(w, r, &b) {
		return
	}
	if err := checkKeys(b.Keys); err != nil {
		writeErr(w, err)
		return
	}
	if err := rt.Typist.SendKeys(r.Context(), r.PathValue("id"), b.Keys, b.ExpectRunID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func textBot(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var b struct {
		_           struct{} `serde:"TextIn"`
		Text        string   `json:"text"`
		Enter       *bool    `json:"enter"`
		ExpectRunID *string  `json:"expect_run_id"`
		Record      *bool    `json:"record"`
	}
	if !decodeJSON(w, r, &b) {
		return
	}
	if len(b.Text) > maxTextBytes {
		writeErr(w, bad(fmt.Sprintf("text is too long (%d bytes, max %d)", len(b.Text), maxTextBytes)))
		return
	}
	enterOn := b.Enter == nil || *b.Enter
	recordOn := b.Record != nil && *b.Record
	m, err := rt.Typist.SendTextRecorded(r.Context(), r.PathValue("id"), b.Text, enterOn, b.ExpectRunID, recordOn)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !recordOn {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	var id any
	if m != nil {
		id = m.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"message_id": id})
}

func composerDraft(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	out, err := rt.Draft.ComposerDraft(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
