package relayauth

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	reservedMessage = "relay_from=daemon 只給 daemon 自己用，不能從 API 帶進來；bot 請帶自己的 bot id 與 X-AM-Bot-Token"
	selfMessage     = "relay_from 不能是收件的那顆 bot 自己：自己送給自己沒有「來源」可標"
	requiredMessage = "relay_from 是 bot 時要帶那顆 bot 自己的 X-AM-Bot-Id／X-AM-Bot-Token（#410 相容期已結束）"
	mismatchMessage = "X-AM-Bot-Id／X-AM-Bot-Token 不是 relay_from 那顆 bot 的；只能以自己的身份轉述"
)

type Relay struct {
	From string
}

func forbidden(reason, message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": reason, "message": message}}
}

func mismatch() *ports.LcError { return forbidden("relay_from_mismatch", mismatchMessage) }

func headerStr(v string) (string, bool) {
	if !httpx.HeaderTextOK(v) {
		return "", false
	}
	return v, true
}

func first(h http.Header, key string) (string, bool) {
	v := h.Values(key)
	if len(v) == 0 {
		return "", false
	}
	return v[0], true
}

func Authenticate(ctx context.Context, s *db.CoreStore, h http.Header, claimed *string, target string) (*Relay, error) {
	if claimed == nil {
		return nil, nil
	}
	c := strings.TrimFunc(*claimed, unicode.IsSpace)
	if c == "" {
		return nil, nil
	}
	if c == agentrelay.DaemonSender {
		return nil, forbidden("relay_from_reserved", reservedMessage)
	}
	if c == strings.TrimFunc(target, unicode.IsSpace) {
		return nil, &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_request", "reason": "relay_self", "message": selfMessage, "relay_from": c}}
	}
	from, verified, err := prove(ctx, s, h, c)
	if err != nil {
		return nil, err
	}
	if !verified {
		return nil, forbidden("relay_from_token_required", requiredMessage)
	}
	return &Relay{From: from}, nil
}

func prove(ctx context.Context, s *db.CoreStore, h http.Header, claimed string) (string, bool, error) {
	if raw, ok := first(h, "X-AM-Bot-Id"); ok {
		id, ok := headerStr(raw)
		if !ok || strings.TrimSpace(id) != claimed {
			return "", false, mismatch()
		}
	}
	raw, presented := first(h, "X-AM-Bot-Token")
	token, _ := headerStr(raw)
	token = strings.TrimSpace(token)
	var b *db.Bot
	if err := s.Read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](ctx, q, claimed)
		return err
	}); err != nil {
		return "", false, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	live := b != nil && b.DeletedAt == nil
	switch {
	case presented && live && token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(b.HookToken)) == 1:
		return b.ID, true, nil
	case presented:
		return "", false, mismatch()
	case live:
		return "", false, nil
	}
	return "", false, &ports.LcError{Kind: ports.LcBad, Message: "relay_from must be a live bot id or `" + agentrelay.DaemonSender + "`"}
}
