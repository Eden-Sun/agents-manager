package ws

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/phoneuse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shellstream"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

const (
	PingEvery         = 20 * time.Second
	SendTimeout       = 30 * time.Second
	MaxConnections    = 64
	MaxInboundBytes   = 64 * 1024
	SessionCheckEvery = time.Second
)

var machineCredentialHeaders = []string{
	"X-AM-Bot-Id", "X-AM-Bot-Token", "X-AM-Child-Spawn-Id", "X-AM-Child-Token", "X-AM-Service-Id", "X-AM-Service-Token",
}

type Options struct {
	Bus               *eventbus.Bus
	Background        *appstate.Background
	UIToken           auth.Token
	Tickets           *wsticket.Store
	AllowLAN          func() bool
	ExtraHosts        []string
	Revoked           func(*http.Request) <-chan struct{}
	CheckSession      func(context.Context) bool
	SessionCheckEvery time.Duration
	Decorate          func(ctx context.Context, data map[string]any)
	PingEvery         time.Duration
	SendTimeout       time.Duration
	MaxConnections    int
	ShellStream       *shellstream.Hub
	Pages             *phoneuse.Tracker
}

type Handler struct {
	o           Options
	connections atomic.Int64
	subscribed  func()
	sessions    sessions
}

func New(o Options) (*Handler, error) {
	if o.AllowLAN != nil && o.Revoked == nil {
		return nil, errors.New("ws: AllowLAN needs Revoked, or external connections outlive disabled access")
	}
	if o.PingEvery <= 0 {
		o.PingEvery = PingEvery
	}
	if o.SendTimeout <= 0 {
		o.SendTimeout = SendTimeout
	}
	if o.MaxConnections <= 0 {
		o.MaxConnections = MaxConnections
	}
	if o.SessionCheckEvery <= 0 {
		o.SessionCheckEvery = SessionCheckEvery
	}
	return &Handler{o: o}, nil
}

func (h *Handler) Connections() int { return int(h.connections.Load()) }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if status, body := upgradeRejection(r); status != 0 {
		reject(w, status, body)
		return
	}
	allowLAN := h.o.AllowLAN != nil && h.o.AllowLAN()
	if !access.OriginOK(r.Host, r.Header.Values("Origin"), allowLAN, h.o.ExtraHosts) {
		reject(w, http.StatusForbidden, "bad origin")
		return
	}
	for _, name := range machineCredentialHeaders {
		if len(r.Header.Values(name)) > 0 {
			reject(w, http.StatusUnauthorized, "mixed credentials")
			return
		}
	}
	query := parseQuery(r.URL.RawQuery)
	token, ok := h.socketToken(query, wsticket.Binding{Purpose: wsticket.PurposeWS})
	if !ok {
		reject(w, http.StatusUnauthorized, "bad token")
		return
	}
	if !h.takeSlot() {
		reject(w, http.StatusServiceUnavailable, "too many websocket connections")
		return
	}
	defer h.connections.Add(-1)
	session, leave, ok := h.enterSession(w, r, token)
	if !ok {
		return
	}
	defer leave()
	var revoked <-chan struct{}
	if h.o.Revoked != nil {
		revoked = h.o.Revoked(r)
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(MaxInboundBytes)
	h.serve(context.WithoutCancel(r.Context()), conn, parseSince(query), revoked, session)
}

func (h *Handler) enterSession(w http.ResponseWriter, r *http.Request, token string) (*sessionWatch, func(), bool) {
	if h.o.CheckSession == nil {
		return nil, func() {}, true
	}
	if !h.o.CheckSession(r.Context()) {
		reject(w, http.StatusServiceUnavailable, "websocket unavailable")
		return nil, nil, false
	}
	watch, leave := h.joinSession(token)
	return watch, leave, true
}

func (h *Handler) socketToken(query map[string]string, bind wsticket.Binding) (string, bool) {
	if presented := query["ticket"]; presented != "" {
		if h.o.Tickets == nil {
			return "", false
		}
		tk, ok := h.o.Tickets.Redeem(presented, bind)
		if !ok || !h.tokenOK(tk.Token) {
			return "", false
		}
		return tk.Token, true
	}
	if presented := query["token"]; presented != "" && h.tokenOK(presented) {
		slog.Warn("ws: legacy ?token= authentication accepted for one release; clients should migrate to tickets")
		return presented, true
	}
	return "", false
}

func (h *Handler) tokenOK(presented string) bool {
	if h.o.UIToken == nil {
		return false
	}
	want, err := h.o.UIToken.Current()
	return err == nil && want != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(want)) == 1
}

func (h *Handler) takeSlot() bool {
	for {
		n := h.connections.Load()
		if n >= int64(h.o.MaxConnections) {
			return false
		}
		if h.connections.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

func (h *Handler) serve(parent context.Context, conn *websocket.Conn, since *uint64, revoked <-chan struct{}, session *sessionWatch) {
	var ended <-chan struct{}
	if session != nil {
		ended = session.gone
	}
	select {
	case <-revoked:
		return
	case <-ended:
		return
	default:
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	report := func([]byte) {}
	if h.o.Pages != nil {
		page := h.o.Pages.Open()
		defer page.Close()
		report = page.Report
	}
	h.o.Background.Go(parent, "ws-reader", func(task context.Context) {
		defer cancel()
		drain(task, conn, report)
	})
	if revoked != nil || ended != nil {
		h.o.Background.Go(parent, "ws-lease", func(task context.Context) {
			defer cancel()
			select {
			case <-revoked:
			case <-ended:
			case <-task.Done():
			case <-ctx.Done():
			}
		})
	}
	h.pump(ctx, conn, since, session)
}

func drain(ctx context.Context, conn *websocket.Conn, report func([]byte)) {
	for {
		kind, r, err := conn.Reader(ctx)
		if err != nil {
			return
		}
		data, err := io.ReadAll(r)
		if err != nil || (kind == websocket.MessageText && !utf8.Valid(data)) {
			return
		}
		if kind == websocket.MessageText {
			report(data)
		}
	}
}

func (h *Handler) pump(ctx context.Context, conn *websocket.Conn, since *uint64, session *sessionWatch) {
	sub := h.o.Bus.Subscribe()
	defer sub.Close()
	if h.subscribed != nil {
		h.subscribed()
	}
	send := func(seq uint64, frame []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		timed, cancel := context.WithTimeout(ctx, h.o.SendTimeout)
		defer cancel()
		if session != nil && !h.frameOK(timed, session, seq) {
			return false
		}
		return conn.Write(timed, websocket.MessageText, frame) == nil
	}
	frame := func(e eventbus.WsEvent) []byte {
		var decorate func(map[string]any)
		if h.o.Decorate != nil {
			decorate = func(data map[string]any) { h.o.Decorate(ctx, data) }
		}
		return e.DecoratedWire(decorate)
	}
	var sentThrough uint64
	if since != nil {
		backlog, ok := h.o.Bus.Backlog(*since)
		if !ok && !send(0, eventbus.ResyncFrame(h.o.Bus.CurrentSeq())) {
			return
		}
		for _, e := range backlog {
			sentThrough = max(sentThrough, e.Seq)
			if !send(e.Seq, frame(e)) {
				return
			}
		}
	}
	ping := time.NewTimer(h.o.PingEvery)
	defer ping.Stop()
	ready := make(chan struct{})
	close(ready)
	for {
		e, wake, err := sub.Poll()
		var lagged *eventbus.LaggedError
		switch {
		case err == nil:
			wake = ready
			if e.Seq > sentThrough {
				sentThrough = e.Seq
				if !send(e.Seq, frame(e)) {
					return
				}
			}
		case errors.As(err, &lagged):
			wake = ready
			if !send(0, eventbus.ResyncFrame(h.o.Bus.CurrentSeq())) {
				return
			}
		case !errors.Is(err, eventbus.ErrEmpty):
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if !send(0, eventbus.PingFrame()) {
				return
			}
			ping.Reset(h.o.PingEvery)
		case <-wake:
		}
	}
}

func upgradeRejection(r *http.Request) (int, string) {
	switch {
	case r.Method != http.MethodGet:
		return http.StatusMethodNotAllowed, "Request method must be `GET`"
	case !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade"):
		return http.StatusBadRequest, "Connection header did not include 'upgrade'"
	case !strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		return http.StatusBadRequest, "`Upgrade` header did not include 'websocket'"
	case len(r.Header.Values("Sec-WebSocket-Key")) == 0:
		return http.StatusBadRequest, "`Sec-WebSocket-Key` header missing"
	case !strings.EqualFold(r.Header.Get("Sec-WebSocket-Version"), "13"):
		return http.StatusBadRequest, "`Sec-WebSocket-Version` header did not include '13'"
	}
	return 0, ""
}

func reject(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func parseQuery(raw string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		out[formDecode(k)] = formDecode(v)
	}
	return out
}

func formDecode(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if decoded, err := url.PathUnescape(s); err == nil {
		return decoded
	}
	return s
}

func parseSince(query map[string]string) *uint64 {
	raw, ok := query["since"]
	if !ok {
		return nil
	}
	if rest, plus := strings.CutPrefix(raw, "+"); plus {
		raw = rest
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}
