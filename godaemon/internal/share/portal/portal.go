package portal

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type Portal struct {
	d              Deps
	limits         *Limits
	streams        *Semaphore
	shareStreams   *PerShareSlots
	tokenLookups   *Semaphore
	uploads        *Semaphore
	uploadQueue    *Semaphore
	shareUploads   *PerShareSlots
	uploadWait     time.Duration
	lists          *listTurns
	downloads      *Semaphore
	shareDownloads *PerShareSlots
	streamIdle     time.Duration
	recheck        time.Duration
	keepAlive      time.Duration
}

func New(d Deps) *Portal {
	return &Portal{
		d:              d,
		limits:         &Limits{},
		streams:        NewSemaphore(MaxStreams),
		shareStreams:   NewPerShareSlots(MaxStreamsPerShare),
		tokenLookups:   NewSemaphore(MaxTokenLookups),
		uploads:        NewSemaphore(UploadSlots),
		uploadQueue:    NewSemaphore(UploadQueueMax),
		shareUploads:   NewPerShareSlots(UploadInflightPerShare),
		uploadWait:     defaultUploadWait,
		lists:          newListTurns(),
		downloads:      NewSemaphore(DownloadSlots),
		shareDownloads: NewPerShareSlots(DownloadsPerShare),
		streamIdle:     admin.TimeoutStreamIdle,
		recheck:        defaultStreamRecheck,
		keepAlive:      StreamKeepAlive,
	}
}

var RacePoint func(point, botID string)

func raceHit(point, botID string) {
	if RacePoint != nil {
		RacePoint(point, botID)
	}
}

func (p *Portal) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{token}", p.page)
	mux.HandleFunc("GET /s/{token}/api/info", p.info)
	mux.HandleFunc("GET /s/{token}/api/messages", p.listMessages)
	mux.HandleFunc("POST /s/{token}/api/messages", p.sendMessage)
	mux.HandleFunc("GET /s/{token}/api/events", p.events)
	mux.HandleFunc("POST /s/{token}/api/upload", p.upload)
	mux.HandleFunc("GET /s/{token}/api/files", p.files)
	mux.HandleFunc("GET /s/{token}/api/files/{name}", p.file)
	mux.HandleFunc("GET /assets/{path...}", p.asset)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { notFound(w) })
	return p.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !cleanPath(r.URL.Path) || r.URL.Path+"/" == assetPrefix {
			notFound(w)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func cleanPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	segs := strings.Split(p[1:], "/")
	for i, s := range segs {
		if s == "." || s == ".." || s == "" && i != len(segs)-1 {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	b, err := serdejson.MarshalSorted(body)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"internal"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable"})
}

func notWired(w http.ResponseWriter, what string) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable", "reason": "not_wired", "what": what, "retryable": false})
}

func tooMany(w http.ResponseWriter, wait uint64, what string) {
	w.Header().Set("Retry-After", strconv.FormatUint(wait, 10))
	writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited", "what": what, "retry_after_s": wait})
}

func bad(w http.ResponseWriter, reason, message string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "reason": reason, "message": message})
}

func authorityHost(authority string) string {
	a := trimRust(authority)
	if rest, ok := strings.CutPrefix(a, "["); ok {
		if host, _, ok := strings.Cut(rest, "]"); ok {
			return asciiLower(host)
		}
	}
	host := a
	if i := strings.LastIndex(a, ":"); i >= 0 {
		tail := a[i+1:]
		if tail != "" && allDigits(tail) {
			host = a[:i]
		}
	}
	return asciiLower(trimRust(host))
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func shareHostAllowed(authority string, configured *string) bool {
	host := authorityHost(authority)
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return configured != nil && host == *configured
}

func configuredShareHost(base string) *string {
	rest, ok := strings.CutPrefix(base, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(base, "http://")
	}
	if !ok {
		return nil
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	var host string
	if inner, ok := strings.CutPrefix(authority, "["); ok {
		host, _, _ = strings.Cut(inner, "]")
	} else {
		host, _, _ = strings.Cut(authority, ":")
	}
	host = asciiLower(trimRust(host))
	if host == "" {
		return nil
	}
	return &host
}

type headerWriter struct {
	http.ResponseWriter
	p       *Portal
	r       *http.Request
	written bool
}

func (h *headerWriter) WriteHeader(status int) {
	if h.written {
		return
	}
	h.written = true
	h.p.applyHeaders(h.ResponseWriter.Header(), h.r, status)
	h.ResponseWriter.WriteHeader(status)
}

func (h *headerWriter) Write(b []byte) (int, error) {
	if !h.written {
		h.WriteHeader(http.StatusOK)
	}
	return h.ResponseWriter.Write(b)
}

func (h *headerWriter) Flush() {
	if !h.written {
		h.WriteHeader(http.StatusOK)
	}
	if f, ok := h.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (h *headerWriter) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (p *Portal) applyHeaders(h http.Header, r *http.Request, status int) {
	embed := status == http.StatusOK && p.embedForPath(r.Context(), r.URL.Path)
	h.Del("Access-Control-Allow-Origin")
	h.Del("Access-Control-Allow-Credentials")
	if status == http.StatusOK && strings.HasPrefix(r.URL.Path, assetPrefix) {
		h.Set("Cache-Control", immutableCache)
	} else {
		h.Set("Cache-Control", "no-store")
	}
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if embed {
		h.Del("X-Frame-Options")
	} else {
		h.Set("X-Frame-Options", "DENY")
	}
	if h.Get("Content-Security-Policy") != InlineImageCSP {
		csp := CSP
		if embed {
			csp = strings.Replace(CSP, cspFrameDeny, cspFrameEmbed, -1)
		}
		h.Set("Content-Security-Policy", csp)
	}
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

func (p *Portal) embedForPath(ctx context.Context, path string) bool {
	rest, ok := strings.CutPrefix(path, "/s/")
	if !ok || p.d.Store == nil {
		return false
	}
	token, _, _ := strings.Cut(rest, "/")
	if token == "" {
		return false
	}
	allowed, err := core.EmbedAllowed(ctx, p.d.Store, token)
	if err != nil {
		slog.Warn("share embed check failed; keeping X-Frame-Options DENY", "error", err)
		return false
	}
	return allowed
}

func (p *Portal) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var configured *string
		if p.d.Env != nil {
			if base := p.d.Env.ShareBaseURL(r.Context()); base != nil {
				configured = configuredShareHost(*base)
			}
		}
		badHost := false
		if r.Host != "" {
			badHost = !validHeaderText(r.Host) || !shareHostAllowed(r.Host, configured)
		}
		if !badHost {
			if origins, ok := r.Header["Origin"]; ok && len(origins) > 0 && validHeaderText(origins[0]) {
				origin := origins[0]
				rest, ok := strings.CutPrefix(origin, "http://")
				if !ok {
					rest, ok = strings.CutPrefix(origin, "https://")
				}
				if !ok || strings.ContainsAny(rest, "/@") || !shareHostAllowed(rest, configured) {
					badHost = true
				}
			}
		}
		hw := &headerWriter{ResponseWriter: w, p: p, r: r}
		if badHost {
			writeJSON(hw, http.StatusForbidden, map[string]any{"error": "bad origin"})
			return
		}
		next.ServeHTTP(hw, r)
		if !hw.written {
			hw.WriteHeader(http.StatusOK)
		}
	})
}

func validHeaderText(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

type lookupErr int

const (
	lookupOK lookupErr = iota
	lookupSaturated
	lookupDB
)

func (p *Portal) resolveToken(ctx context.Context, token string) (*string, lookupErr) {
	if !core.TokenShapeOK(token) {
		return nil, lookupOK
	}
	permit, ok := p.tokenLookups.TryAcquire()
	if !ok {
		return nil, lookupSaturated
	}
	defer permit.Release()
	id, err := core.ResolveShare(ctx, p.d.Store, token)
	if err != nil {
		slog.Warn("share token lookup failed", "error", err)
		return nil, lookupDB
	}
	return id, lookupOK
}

func (p *Portal) botFor(w http.ResponseWriter, r *http.Request, token string) (string, bool) {
	if !p.d.wired() {
		unavailable(w)
		return "", false
	}
	id, e := p.resolveToken(r.Context(), token)
	switch {
	case e != lookupOK:
		unavailable(w)
		return "", false
	case id == nil:
		notFound(w)
		return "", false
	}
	p.touchIfStale(r.Context(), *id)
	return *id, true
}

func (p *Portal) touchIfStale(ctx context.Context, botID string) {
	if _, limited := p.limits.Take(botID, "touch", 1, time.Minute); limited {
		return
	}
	var fresh int64
	err := p.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlFreshTouch, botID, db.IsoIn(-60))
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&fresh)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	switch {
	case err != nil:
		slog.Warn("share last-used telemetry check failed", "bot", botID, "error", err)
	case fresh == 0:
		core.TouchShare(ctx, p.d.Store, botID)
	}
}

type authFail int

const (
	authOK authFail = iota
	authNotFound
	authUnavailable
)

func (p *Portal) authorityLock(ctx context.Context, token, botID string) (ports.BotLockGuard, authFail) {
	if !p.d.wired() {
		return nil, authUnavailable
	}
	g, err := p.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return nil, authUnavailable
	}
	id, e := p.resolveToken(ctx, token)
	switch {
	case e != lookupOK:
		g.Unlock()
		return nil, authUnavailable
	case id == nil || *id != botID:
		g.Unlock()
		return nil, authNotFound
	}
	p.touchIfStale(ctx, botID)
	return g, authOK
}

func writeAuthFail(w http.ResponseWriter, f authFail) {
	if f == authNotFound {
		notFound(w)
		return
	}
	unavailable(w)
}

func (p *Portal) authorizedBot(w http.ResponseWriter, r *http.Request, token string) (string, ports.BotLockGuard, bool) {
	botID, ok := p.botFor(w, r, token)
	if !ok {
		return "", nil, false
	}
	g, f := p.authorityLock(r.Context(), token, botID)
	if f != authOK {
		writeAuthFail(w, f)
		return "", nil, false
	}
	return botID, g, true
}
