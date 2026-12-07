package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Kind int

const (
	Unauthenticated Kind = iota
	User
	Bot
	Service
)

type Principal struct {
	Kind      Kind
	BotID     string
	ServiceID string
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
	UIToken        string
	ServiceTokens  map[string]string
	FleetOperators []string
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

func LoadServiceTokens(dataDir string, ids ...string) map[string]string {
	out := map[string]string{}
	for _, id := range ids {
		raw, err := os.ReadFile(filepath.Join(dataDir, serviceTokenDir, id+".token"))
		if err != nil {
			continue
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			out[id] = tok
		}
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
		if hasBot || hasService || hasUI {
			return Principal{}, unauthorized()
		}
		return Principal{}, rv.resolveChild(h)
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
	if !hasUI || !constantEqual(h.Get(headerUIToken), rv.UIToken) {
		return Principal{}, unauthorized()
	}
	return Principal{Kind: User}, nil
}

func (rv Resolver) resolveService(h http.Header) (Principal, *Rejection) {
	id := strings.TrimSpace(h.Get(headerServiceID))
	token := strings.TrimSpace(h.Get(headerServiceTok))
	if id == "" || token == "" {
		return Principal{}, unauthorized()
	}
	expected, ok := rv.ServiceTokens[id]
	if !ok || !constantEqual(token, expected) {
		return Principal{}, unauthorized()
	}
	return Principal{Kind: Service, ServiceID: id}, nil
}

func (rv Resolver) resolveBot(h http.Header) (Principal, *Rejection) {
	id := strings.TrimSpace(h.Get(headerBotID))
	token := strings.TrimSpace(h.Get(headerBotToken))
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

func (rv Resolver) resolveChild(h http.Header) *Rejection {
	spawn := h.Get(headerChildSpawn)
	token := h.Get(headerChildToken)
	var hash, parent, state, expires, host, childID, runID sql.NullString
	err := rv.DB.QueryRow(
		"SELECT token_hash, parent_bot_id, state, expires_at, host, child_bot_id, run_id FROM child_credentials WHERE spawn_id = ?",
		spawn,
	).Scan(&hash, &parent, &state, &expires, &host, &childID, &runID)
	if errors.Is(err, sql.ErrNoRows) {
		return unauthorized()
	}
	if err != nil {
		return unavailable()
	}
	if token == "" || !constantEqual(hashToken(token), hash.String) {
		return unauthorized()
	}
	if state.String == "pending" {
		exp, perr := time.Parse(time.RFC3339Nano, expires.String)
		if perr != nil {
			return unavailable()
		}
		if exp.After(time.Now().UTC()) {
			return &Rejection{Status: http.StatusConflict, Body: `{"error":"child_not_registered"}`}
		}
		return unauthorized()
	}
	if state.String != "active" || !childID.Valid || !runID.Valid {
		return unauthorized()
	}
	pb, found, err := rv.bot(parent.String)
	if err != nil {
		return unavailable()
	}
	if !found || pb.deleted.Valid {
		return unauthorized()
	}
	cb, found, err := rv.bot(childID.String)
	if err != nil {
		return unavailable()
	}
	if !found || cb.deleted.Valid || cb.managedBy != "child" || !cb.parent.Valid || cb.parent.String != parent.String {
		return unauthorized()
	}
	currentHost, err := rv.botHost(childID.String)
	if err != nil {
		return unavailable()
	}
	if currentHost != host.String {
		return unauthorized()
	}
	return unavailable()
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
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
