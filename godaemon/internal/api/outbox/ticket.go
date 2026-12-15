package outbox

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
)

const ticketTTL = 2 * time.Minute

var ticketKey []byte

func init() {
	ticketKey = make([]byte, 32)
	if _, err := rand.Read(ticketKey); err != nil {
		panic(err)
	}
}

type ticketClaims struct {
	BotID  string `json:"bot_id"`
	Name   string `json:"name"`
	Inline bool   `json:"inline"`
	Exp    int64  `json:"exp"`
}

func mintTicket(botID, name string, inline bool, now time.Time) string {
	payload, err := json.Marshal(ticketClaims{BotID: botID, Name: name, Inline: inline, Exp: now.Add(ticketTTL).Unix()})
	if err != nil {
		return ""
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, ticketKey)
	mac.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func verifyTicket(token string, now time.Time) (ticketClaims, bool) {
	body, sig, ok := splitTicket(token)
	if !ok {
		return ticketClaims{}, false
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return ticketClaims{}, false
	}
	mac := hmac.New(sha256.New, ticketKey)
	mac.Write([]byte(body))
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ticketClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return ticketClaims{}, false
	}
	var claims ticketClaims
	if err := json.Unmarshal(raw, &claims); err != nil || claims.BotID == "" || claims.Name == "" || claims.Exp <= now.Unix() {
		return ticketClaims{}, false
	}
	return claims, true
}

func splitTicket(token string) (string, string, bool) {
	for i := 0; i < len(token); i++ {
		if token[i] == '.' {
			if i == 0 || i == len(token)-1 {
				return "", "", false
			}
			return token[:i], token[i+1:], true
		}
	}
	return "", "", false
}

func ticketBaseName(name string) string {
	return path.Base(name)
}

func ticketPost(w http.ResponseWriter, r *http.Request) {
	d := *deps.Current()
	id := r.PathValue("id")
	var name string
	var inline bool
	if !axumjson.Decode(r, map[string]axumjson.Field{
		"name":   {Dst: &name, Required: true},
		"inline": {Dst: &inline},
	}) || name == "" {
		apierr.JSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": "name required"})
		return
	}
	if !ticketTargetOK(w, r, d, id, name) {
		return
	}
	token := mintTicket(id, name, inline, time.Now())
	if token == "" {
		apierr.JSON(w, http.StatusInternalServerError, map[string]any{"error": "internal"})
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"url": "/api/outbox-ticket/" + token + "/" + url.PathEscape(ticketBaseName(name))})
}

func ticketTargetOK(w http.ResponseWriter, r *http.Request, d deps.Deps, id, name string) bool {
	if isAgyPath(name) {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		return false
	}
	if env := remoteFor(d); env != nil {
		if _, _, ok := outbox.AgyOutboxName(name); ok {
			apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
			return false
		}
		target, err := outboxremote.ResolveTarget(r.Context(), env, id)
		if err != nil {
			writeRemoteErr(w, err)
			return false
		}
		if target != nil {
			return true
		}
		if _, ok := outbox.DirFor(d.DataDir, id); !ok {
			writeRemoteErr(w, lcNotFound("bot"))
			return false
		}
		f, _, ok := outbox.OpenDownload(d.DataDir, id, name)
		if !ok {
			writeRemoteErr(w, lcNotFound("file"))
			return false
		}
		f.Close()
		return true
	}
	if _, ok := lookupPlace(d, r, id); !ok {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
		return false
	}
	f, _, ok := outbox.OpenDownload(d.DataDir, id, name)
	if !ok {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		return false
	}
	f.Close()
	return true
}

func ticketGet(w http.ResponseWriter, r *http.Request) {
	claims, ok := verifyTicket(r.PathValue("ticket"), time.Now())
	if !ok {
		apierr.JSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "invalid_ticket"})
		return
	}
	if r.PathValue("name") != ticketBaseName(claims.Name) {
		apierr.JSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "invalid_ticket"})
		return
	}
	if isAgyPath(claims.Name) {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		return
	}
	d := *deps.Current()
	q := url.Values{"path": {claims.Name}}
	if claims.Inline {
		q.Set("inline", "1")
	}
	clone := r.Clone(r.Context())
	clone.URL = cloneURL(r, q.Encode())
	clone.RequestURI = clone.URL.RequestURI()
	if env := remoteFor(d); env != nil {
		fileLive(w, clone, d, env, claims.BotID)
		return
	}
	serveLocalTicketFile(w, clone, d, claims.BotID, claims.Name, claims.Inline)
}

func cloneURL(r *http.Request, rawQuery string) *url.URL {
	u := *r.URL
	u.RawQuery = rawQuery
	u.RawPath = ""
	return &u
}

func serveLocalTicketFile(w http.ResponseWriter, r *http.Request, d deps.Deps, id, name string, inline bool) {
	if _, ok := lookupPlace(d, r, id); !ok {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "bot"})
		return
	}
	f, realName, ok := outbox.OpenDownload(d.DataDir, id, name)
	if !ok {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		return
	}
	defer f.Close()
	size, ok := outbox.DownloadSize(f)
	if !ok {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "file"})
		return
	}
	writeDownloadHeaders(w, outbox.MimeOf(realName), realName, size, inline && outbox.IsInlineAllowed(realName))
	if _, err := io.CopyN(w, f, size); err != nil {
		panic(http.ErrAbortHandler)
	}
}
