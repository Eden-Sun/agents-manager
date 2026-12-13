package miscwrites

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	previewLines    = 40
	maxPreviewLines = 500
)

type PaneText struct {
	ports.HerdrPaneRead
	Cols, Rows *uint32
}

type PaneReader interface {
	ReadPane(ctx context.Context, host, paneID, socket string, lines uint32) (PaneText, error)
}

type Mem struct {
	Service *memproc.Service
	Known   func(ctx context.Context, host string) bool
	Panes   PaneReader
}

func unknownHost(host string) error {
	return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{
		"error": "not_found", "what": "host", "host": host, "message": "unknown host `" + host + "`",
	}}
}

func killPID(body map[string]any) (int32, error) {
	if n, ok := body["pid"].(json.Number); ok {
		if pid, err := strconv.ParseInt(n.String(), 10, 64); err == nil && pid > 0 && pid <= math.MaxInt32 {
			return int32(pid), nil
		}
	}
	return 0, bad("pid must be a positive integer")
}

func killSignal(body map[string]any) (string, error) {
	given := body["signal"]
	if given == nil {
		return "TERM", nil
	}
	if s, ok := given.(string); ok {
		for _, sig := range []string{"TERM", "KILL"} {
			if len(s) == len(sig) && strings.EqualFold(s, sig) {
				return sig, nil
			}
		}
	}
	return "", &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_signal", "signal": given, "allowed": []string{"TERM", "KILL"}}}
}

func killDenied(host string, pid int32, d *memproc.KillDenial) error {
	switch d.Kind {
	case memproc.DenyNotInTree:
		return bad(fmt.Sprintf("pid %d 不在 %s 的 herdr 樹裡", pid, host))
	case memproc.DenyHerdr:
		return bad("不能砍 herdr 本身")
	case memproc.DenyDaemon:
		return bad("不能砍 AG Man 自己（或它開的 ssh／helper）")
	case memproc.DenyPIDChanged:
		return ports.NewLcConflict("pid_changed", map[string]any{"pid": pid, "message": "這個 pid 已經不是剛才那一顆行程了，沒有送出任何訊號；重新整理清單再試"})
	case memproc.DenyBot:
		return ports.NewLcConflict("bot_process", map[string]any{"bot_id": d.BotID, "message": "這是 AG Man 的 bot，請用停止 bot"})
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: "unknown kill refusal " + d.Kind}
}

func killProcess(rt *Runtime, r *http.Request) (response, error) {
	var raw any
	if err := axumbody.Decode(r, &raw); err != nil {
		return response{}, err
	}
	body, _ := raw.(map[string]any)
	host, ok := body["host"].(string)
	if !ok {
		host = localHost
	}
	pid, err := killPID(body)
	if err != nil {
		return response{}, err
	}
	signal, err := killSignal(body)
	if err != nil {
		return response{}, err
	}
	if !rt.Mem.Known(r.Context(), host) {
		return response{}, unknownHost(host)
	}
	out, denied, err := rt.Mem.Service.Kill(r.Context(), host, pid, signal)
	switch {
	case err != nil:
		return response{}, upstream(err)
	case denied != nil:
		return response{}, killDenied(host, pid, denied)
	}
	return response{status: http.StatusOK, body: out}, nil
}

func previewLineCount(raw string) uint32 {
	n, err := strconv.ParseUint(strings.TrimPrefix(raw, "+"), 10, 32)
	if err != nil {
		return previewLines
	}
	return uint32(min(max(n, 1), maxPreviewLines))
}

func panePreview(rt *Runtime, r *http.Request) (response, error) {
	q := axumjson.QueryMap(r.URL.RawQuery)
	host, given := q["host"]
	if !given {
		host = localHost
	}
	pane := q["pane_id"]
	if pane == "" {
		return response{}, bad("pane_id required")
	}
	if !rt.Mem.Known(r.Context(), host) {
		return response{}, unknownHost(host)
	}
	read, err := rt.Mem.Panes.ReadPane(r.Context(), host, pane, q["socket"], previewLineCount(q["lines"]))
	if err != nil {
		return response{}, err
	}
	return response{status: http.StatusOK, body: map[string]any{
		"host": host, "pane_id": pane,
		"source": read.Source, "text": read.Text, "revision": read.Revision, "truncated": read.Truncated,
		"columns": read.Cols, "rows": read.Rows,
	}}, nil
}
