package ws

import (
	"context"
	"net/http"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shellstream"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

func streamParamError(query map[string]string) string {
	source, ok := query["source"]
	if !ok {
		source = "visible"
	}
	format, ok := query["format"]
	if !ok {
		format = "ansi"
	}
	switch {
	case format != "ansi":
		return "bad_format"
	case source != "visible":
		return "bad_source"
	}
	return ""
}

func (h *Handler) ServeShellStream(w http.ResponseWriter, r *http.Request) {
	name, paneID := r.PathValue("name"), r.PathValue("pane_id")
	for _, p := range [][2]string{{"name", name}, {"pane_id", paneID}} {
		if !utf8.ValidString(p[1]) {
			reject(w, http.StatusBadRequest, "Invalid URL: Invalid UTF-8 in `"+p[0]+"`")
			return
		}
	}
	if status, body := upgradeRejection(r); status != 0 {
		reject(w, status, body)
		return
	}
	allowLAN := h.o.AllowLAN != nil && h.o.AllowLAN()
	if !access.OriginOK(r.Host, r.Header.Values("Origin"), allowLAN, h.o.ExtraHosts) {
		reject(w, http.StatusForbidden, "bad origin")
		return
	}
	for _, header := range machineCredentialHeaders {
		if len(r.Header.Values(header)) > 0 {
			reject(w, http.StatusUnauthorized, "mixed credentials")
			return
		}
	}
	query := parseQuery(r.URL.RawQuery)
	token, ok := h.socketToken(query, wsticket.Binding{Purpose: wsticket.PurposeShell, Host: name, PaneID: paneID})
	if !ok {
		reject(w, http.StatusUnauthorized, "bad token")
		return
	}
	paramError := streamParamError(query)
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
	var ended <-chan struct{}
	if session != nil {
		ended = session.gone
	}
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
	parent := context.WithoutCancel(r.Context())
	if paramError != "" {
		_ = conn.Write(parent, websocket.MessageText, shellstream.ErrorMessage(paramError))
		return
	}
	if h.o.ShellStream == nil {
		return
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
	h.o.Background.Go(parent, "shell-stream-lease", func(task context.Context) {
		defer cancel()
		select {
		case <-revoked:
		case <-ended:
		case <-task.Done():
		case <-ctx.Done():
		}
	})
	h.o.ShellStream.Serve(ctx, conn, name, paneID, h.o.SendTimeout)
}
