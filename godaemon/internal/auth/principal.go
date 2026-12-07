package auth

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type Kind int

const (
	Unauthenticated Kind = iota
	User
	Bot
)

type Principal struct {
	Kind  Kind
	BotID string
}

type Rejection struct {
	Status int
	Body   string
}

const (
	headerBotID      = "X-AM-Bot-Id"
	headerBotToken   = "X-AM-Bot-Token"
	headerUIToken    = "X-AM-Token"
	headerServiceID  = "X-AM-Service-Id"
	headerServiceTok = "X-AM-Service-Token"
	headerChildSpawn = "X-AM-Child-Spawn-Id"
	headerChildToken = "X-AM-Child-Token"
	uiTokenFile      = "ui-token"
)

const (
	bodyUnauthorized = `{"error":"missing or bad API credential"}`
	bodyRestricted   = `{"error":"forbidden","reason":"restricted_bot"}`
)

type Resolver struct {
	DB      *sql.DB
	UIToken string
}

func LoadUIToken(dataDir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dataDir, uiTokenFile))
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", errors.New("ui-token 是空的")
	}
	return tok, nil
}

func (rv Resolver) Resolve(r *http.Request) (Principal, *Rejection) {
	h := r.Header
	hasBot := present(h, headerBotID) || present(h, headerBotToken)
	hasUI := present(h, headerUIToken)
	if present(h, headerServiceID) || present(h, headerServiceTok) || present(h, headerChildSpawn) || present(h, headerChildToken) {
		return Principal{}, unauthorized()
	}
	if hasBot {
		if hasUI {
			return Principal{}, unauthorized()
		}
		return rv.resolveBot(h)
	}
	if !hasUI || !constantEqual(h.Get(headerUIToken), rv.UIToken) {
		return Principal{}, unauthorized()
	}
	return Principal{Kind: User}, nil
}

func (rv Resolver) resolveBot(h http.Header) (Principal, *Rejection) {
	id := strings.TrimSpace(h.Get(headerBotID))
	token := strings.TrimSpace(h.Get(headerBotToken))
	if id == "" || token == "" {
		return Principal{}, unauthorized()
	}
	var hookToken string
	var deletedAt sql.NullString
	err := rv.DB.QueryRow("SELECT hook_token, deleted_at FROM bots WHERE id = ?", id).Scan(&hookToken, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, unauthorized()
	}
	if err != nil {
		return Principal{}, &Rejection{Status: http.StatusServiceUnavailable}
	}
	if deletedAt.Valid || !constantEqual(token, hookToken) {
		return Principal{}, unauthorized()
	}
	restricted, err := isRestricted(rv.DB, id)
	if err != nil || restricted {
		return Principal{}, &Rejection{Status: http.StatusForbidden, Body: bodyRestricted}
	}
	return Principal{Kind: Bot, BotID: id}, nil
}

func isRestricted(db *sql.DB, botID string) (bool, error) {
	var found int
	err := db.QueryRow("SELECT 1 FROM shared_bots WHERE bot_id = ? AND profile = 'restricted'", botID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func present(h http.Header, name string) bool {
	return len(h.Values(name)) > 0
}

func constantEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func unauthorized() *Rejection {
	return &Rejection{Status: http.StatusUnauthorized, Body: bodyUnauthorized}
}
