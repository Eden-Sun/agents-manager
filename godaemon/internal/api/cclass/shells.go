package cclass

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const (
	MaxShellsPerHost = 8
	MaxTextBytes     = 256 * 1024
	MaxKeys          = 64
	maxKeyLen        = 32
	echoDelay        = 5 * time.Millisecond
)

type HostShell struct {
	Host         string `json:"host"`
	HerdrSession string `json:"herdr_session"`
	WorkspaceID  string `json:"workspace_id"`
	TabID        string `json:"tab_id"`
	PaneID       string `json:"pane_id"`
	CWD          string `json:"cwd"`
	CreatedAt    string `json:"created_at"`
}

type HostShells interface {
	Open(ctx context.Context, host string, cwd *string) (HostShell, error)
	List(ctx context.Context, host string) ([]HostShell, error)
	Read(ctx context.Context, host, paneID, source string, lines uint32, ansi bool) (map[string]any, error)
	SendText(ctx context.Context, host, paneID, text string, enter bool) error
	SendKeys(ctx context.Context, host, paneID string, keys []string) error
	EchoTerminal(ctx context.Context, host, paneID string) (map[string]any, error)
	CloseConfirmed(ctx context.Context, host, paneID string, confirmed bool) error
	ClearDraft(ctx context.Context, host, paneID string)
}

type LoginAssist interface {
	Status(ctx context.Context, host, paneID string) (map[string]any, error)
	SubmitCode(ctx context.Context, host, paneID, code string) (map[string]any, error)
}

func init() {
	routeGet("/api/hosts/{name}/shells", deps.UserOnly, listHostShells)
	routeWrite(http.MethodPost, "/api/hosts/{name}/shells", deps.UserOnly, openHostShell)
	routeWrite(http.MethodDelete, "/api/hosts/{name}/shells/{pane_id}", deps.UserOnly, closeHostShell)
	routeGet("/api/hosts/{name}/shells/{pane_id}/terminal", deps.UserOnly, hostShellTerminal)
	routeWrite(http.MethodPost, "/api/hosts/{name}/shells/{pane_id}/text", deps.UserOnly, hostShellText)
	routeGet("/api/hosts/{name}/shells/{pane_id}/login", deps.UserOnly, hostShellLoginStatus)
	routeWrite(http.MethodPost, "/api/hosts/{name}/shells/{pane_id}/login/code", deps.UserOnly, hostShellLoginCode)
	routeWrite(http.MethodPost, "/api/hosts/{name}/shells/{pane_id}/keys", deps.UserOnly, hostShellKeys)
}

func CheckText(text string) error {
	if len(text) > MaxTextBytes {
		return bad(fmt.Sprintf("text is too long (%d bytes, max %d)", len(text), MaxTextBytes))
	}
	return nil
}

func CheckKeys(keys []string) error {
	if len(keys) == 0 {
		return bad("keys must not be empty")
	}
	if len(keys) > MaxKeys {
		return bad(fmt.Sprintf("too many keys (%d, max %d)", len(keys), MaxKeys))
	}
	for _, k := range keys {
		if k == "" || utf8.RuneCountInString(k) > maxKeyLen || strings.IndexFunc(k, func(c rune) bool { return unicode.IsControl(c) || unicode.IsSpace(c) }) >= 0 {
			return bad(fmt.Sprintf("bad key name %s", core.RustStrDebug(k)))
		}
	}
	return nil
}

func shells(rt *Runtime) (HostShells, error) {
	if rt.Shells == nil {
		return nil, notWired("host_shells")
	}
	return rt.Shells, nil
}

func lastQuery(r *http.Request, key string) (string, bool) {
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		vals = r.URL.Query()
	}
	vs, ok := vals[key]
	if !ok || len(vs) == 0 {
		return "", false
	}
	return vs[len(vs)-1], true
}

func queryFlag(r *http.Request, key string) bool {
	v, ok := lastQuery(r, key)
	if !ok {
		return false
	}
	switch strings.TrimSpace(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func parseU32(s string) (uint32, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 32)
	return uint32(n), err == nil
}

func listHostShells(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	sh, err := shells(q.rt)
	if err != nil {
		return nil, err
	}
	host := q.PathValue("name")
	list, err := sh.List(ctx, host)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []HostShell{}
	}
	return map[string]any{"host": host, "shells": list, "max": MaxShellsPerHost}, nil
}

type newShell struct {
	_   struct{} `serde:"NewShell"`
	CWD *string  `json:"cwd"`
}

func openHostShell(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var body newShell
	if err := axumjson.OptionalBody(q.Request, &body); err != nil {
		return nil, err
	}
	sh, err := shells(q.rt)
	if err != nil {
		return nil, err
	}
	return sh.Open(ctx, q.PathValue("name"), body.CWD)
}

func hostShellTerminal(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	source, ok := lastQuery(q.Request, "source")
	if !ok {
		source = "visible"
	}
	lines := uint32(200)
	if raw, ok := lastQuery(q.Request, "lines"); ok {
		if n, ok := parseU32(raw); ok {
			lines = min(max(n, 1), 2000)
		}
	}
	ansi := false
	if f, ok := lastQuery(q.Request, "format"); ok {
		switch f {
		case "text":
		case "ansi":
			ansi = true
		default:
			return nil, bad("bad format")
		}
	}
	sh, err := shells(q.rt)
	if err != nil {
		return nil, err
	}
	return sh.Read(ctx, q.PathValue("name"), q.PathValue("pane_id"), source, lines, ansi)
}

func echoAfterSend(ctx context.Context, rt *Runtime, sh HostShells, host, paneID string, want bool) map[string]any {
	if !want {
		return map[string]any{}
	}
	rt.sleep(ctx, echoDelay)
	terminal, err := sh.EchoTerminal(ctx, host, paneID)
	if err != nil {
		slog.Warn("shell echo read failed after a successful send", "error", err)
		return map[string]any{"terminal": nil}
	}
	return map[string]any{"terminal": terminal}
}

func echoWanted(r *http.Request) bool {
	v, ok := lastQuery(r, "echo")
	return ok && v == "ansi"
}

type shellTextIn struct {
	_     struct{} `serde:"ShellTextIn"`
	Text  string   `json:"text"`
	Enter *bool    `json:"enter"`
}

func hostShellText(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var b shellTextIn
	if err := axumjson.Body(q.Request, &b); err != nil {
		return nil, err
	}
	if err := CheckText(b.Text); err != nil {
		return nil, err
	}
	sh, err := shells(q.rt)
	if err != nil {
		return nil, err
	}
	host, pane := q.PathValue("name"), q.PathValue("pane_id")
	enter := b.Enter == nil || *b.Enter
	if err := sh.SendText(ctx, host, pane, b.Text, enter); err != nil {
		return nil, err
	}
	wakeStream(q.rt, host, pane)
	return echoAfterSend(ctx, q.rt, sh, host, pane, echoWanted(q.Request)), nil
}

type shellKeysIn struct {
	_    struct{} `serde:"ShellKeysIn"`
	Keys []string `json:"keys"`
}

func hostShellKeys(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var b shellKeysIn
	if err := axumjson.Body(q.Request, &b); err != nil {
		return nil, err
	}
	if err := CheckKeys(b.Keys); err != nil {
		return nil, err
	}
	sh, err := shells(q.rt)
	if err != nil {
		return nil, err
	}
	host, pane := q.PathValue("name"), q.PathValue("pane_id")
	if err := sh.SendKeys(ctx, host, pane, b.Keys); err != nil {
		return nil, err
	}
	wakeStream(q.rt, host, pane)
	return echoAfterSend(ctx, q.rt, sh, host, pane, echoWanted(q.Request)), nil
}

func closeHostShell(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	sh, err := shells(q.rt)
	if err != nil {
		return nil, err
	}
	host, pane := q.PathValue("name"), q.PathValue("pane_id")
	if err := sh.CloseConfirmed(ctx, host, pane, queryFlag(q.Request, "confirm")); err != nil {
		return nil, err
	}
	sh.ClearDraft(ctx, host, pane)
	return map[string]any{}, nil
}

func loginAssist(rt *Runtime) (LoginAssist, error) {
	if rt.Login == nil {
		return nil, notWired("login_assist")
	}
	return rt.Login, nil
}

func noStore(body map[string]any) response {
	return response{status: http.StatusOK, body: body, headers: map[string]string{"Cache-Control": "no-store"}}
}

func hostShellLoginStatus(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	la, err := loginAssist(q.rt)
	if err != nil {
		return nil, err
	}
	v, err := la.Status(ctx, q.PathValue("name"), q.PathValue("pane_id"))
	if err != nil {
		return nil, err
	}
	return noStore(v), nil
}

type loginCodeIn struct {
	_    struct{} `serde:"LoginCodeIn"`
	Code string   `json:"code"`
}

func hostShellLoginCode(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var b loginCodeIn
	if err := axumjson.Body(q.Request, &b); err != nil {
		return nil, err
	}
	la, err := loginAssist(q.rt)
	if err != nil {
		return nil, err
	}
	v, err := la.SubmitCode(ctx, q.PathValue("name"), q.PathValue("pane_id"), b.Code)
	if err != nil {
		return nil, err
	}
	return noStore(v), nil
}
