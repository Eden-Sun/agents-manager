package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
)

type Kind int

const (
	Unauthenticated Kind = iota
	User
	Bot
	Service
	Child
)

type Principal struct {
	Kind        Kind
	BotID       string
	ServiceID   string
	ChildID     string
	ParentBotID string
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
	serviceTokenDir  = "service-tokens"
)

const (
	bodyUnauthorized = `{"error":"missing or bad API credential"}`
	bodyRestricted   = `{"error":"forbidden","reason":"restricted_bot"}`
	bodyUserOnly     = `{"error":"forbidden","reason":"user_only"}`
)

type Resolver struct {
	DB             *sql.DB
	UIToken        Token
	ServiceTokens  map[string]Token
	FleetOperators func(ctx context.Context) []string
	Child          ChildAuthenticator
	memo           *requestMemo
}

func LoadUIToken(dataDir string) (string, error) {
	t, err := NewFileToken(filepath.Join(dataDir, uiTokenFile))
	if err != nil {
		return "", err
	}
	return t.Current()
}

func ServiceTokenPath(id string) string { return filepath.Join(serviceTokenDir, id+".token") }

func ServiceTokenSources(dataDir string, ids ...string) map[string]Token {
	out := map[string]Token{}
	for _, id := range ids {
		out[id] = &FileToken{path: filepath.Join(dataDir, ServiceTokenPath(id))}
	}
	return out
}

func (rv Resolver) Resolve(r *http.Request) (Principal, *Rejection) {
	h := r.Header
	hasBot := present(h, headerBotID) || present(h, headerBotToken)
	hasService := present(h, headerServiceID) || present(h, headerServiceTok)
	hasChild := present(h, headerChildSpawn) || present(h, headerChildToken)
	hasUI := present(h, headerUIToken)
	if hasChild {
		return rv.resolveChild(r, hasBot || hasService || hasUI)
	}
	if hasBot || hasService {
		if hasBot == hasService || hasUI {
			return Principal{}, unauthorized()
		}
		if hasService {
			return rv.resolveService(h)
		}
		return rv.resolveBot(h)
	}
	if !hasUI || !tokenMatches(rv.UIToken, h.Get(headerUIToken)) {
		return Principal{}, unauthorized()
	}
	return Principal{Kind: User}, nil
}

func (rv Resolver) resolveService(h http.Header) (Principal, *Rejection) {
	id := headerText(h, headerServiceID)
	token := headerText(h, headerServiceTok)
	if id == "" || token == "" {
		return Principal{}, unauthorized()
	}
	src, ok := rv.ServiceTokens[id]
	if !ok || !tokenMatches(src, token) {
		return Principal{}, unauthorized()
	}
	return Principal{Kind: Service, ServiceID: id}, nil
}

func (rv Resolver) resolveBot(h http.Header) (Principal, *Rejection) {
	id := headerText(h, headerBotID)
	token := headerText(h, headerBotToken)
	if id == "" || token == "" {
		return Principal{}, unauthorized()
	}
	b, found, err := rv.bot(id)
	if err != nil {
		return Principal{}, unavailable()
	}
	if !found || b.deleted.Valid || !constantEqual(token, b.hookToken) {
		return Principal{}, unauthorized()
	}
	restricted, err := rv.isRestricted(id)
	if err != nil || restricted {
		return Principal{}, &Rejection{Status: http.StatusForbidden, Body: bodyRestricted}
	}
	return Principal{Kind: Bot, BotID: id}, nil
}

func (rv Resolver) isRestricted(botID string) (bool, error) {
	var found int
	err := rv.DB.QueryRow("SELECT 1 FROM shared_bots WHERE bot_id = ? AND profile = 'restricted'", botID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func CarriesChildCredentials(h http.Header) bool {
	return present(h, headerChildSpawn) || present(h, headerChildToken)
}

func IsUserRequest(h http.Header, uiToken Token) bool {
	if present(h, headerBotID) || present(h, headerBotToken) || present(h, headerServiceID) ||
		present(h, headerServiceTok) || CarriesChildCredentials(h) {
		return false
	}
	return present(h, headerUIToken) && tokenMatches(uiToken, h.Get(headerUIToken))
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

func unavailable() *Rejection {
	return &Rejection{Status: http.StatusServiceUnavailable}
}

func headerText(h http.Header, key string) string {
	return strings.TrimSpace(headerVisible(h, key))
}

func headerVisible(h http.Header, key string) string {
	raw := h.Get(key)
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return ""
		}
	}
	return raw
}
