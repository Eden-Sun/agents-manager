package winbg

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	host "github.com/Eden-Sun/agents-manager/godaemon/internal/winbg"
)

const (
	group     = "windows-background"
	path      = "/api/windows/background"
	stopDelay = 300 * time.Millisecond
)

type Host struct {
	Background   bool
	Autostart    func(context.Context) (host.Autostart, error)
	SetAutostart func(context.Context, bool) error
	Stop         func()
}

var current atomic.Pointer[Host]

func Configure(h *Host) { current.Store(h) }

func init() {
	deps.RouteGroup(path, group, deps.UserOnly, serve(get))
	deps.RouteWrite(http.MethodPut, path+"/autostart", group, deps.UserOnly, serve(putAutostart))
	deps.RouteWrite(http.MethodPost, path+"/stop", group, deps.UserOnly, serve(postStop))
}

func serve(h func(*Host, http.ResponseWriter, *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		if rt.Stop == nil {
			reply(w, http.StatusUnprocessableEntity, map[string]any{"error": "windows_only", "reason": "windows_only"})
			return
		}
		h(rt, w, r)
	})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, host.ErrCommandTooLong) {
		status = http.StatusConflict
	}
	reply(w, status, map[string]any{"error": "autostart_failed", "message": err.Error()})
}

func state(rt *Host, w http.ResponseWriter, r *http.Request) {
	auto, err := rt.Autostart(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	mode := "console"
	if rt.Background {
		mode = "background"
	}
	reply(w, http.StatusOK, map[string]any{
		"mode": mode, "autostart": auto.State, "autostart_path": auto.Path, "autostart_path_exists": auto.PathExists,
	})
}

func get(rt *Host, w http.ResponseWriter, r *http.Request) { state(rt, w, r) }

func putAutostart(rt *Host, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body); err != nil || body.Enabled == nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": "enabled must be true or false"})
		return
	}
	if err := rt.SetAutostart(r.Context(), *body.Enabled); err != nil {
		fail(w, err)
		return
	}
	state(rt, w, r)
}

func postStop(rt *Host, w http.ResponseWriter, _ *http.Request) {
	reply(w, http.StatusAccepted, map[string]any{"ok": true})
	go func() {
		defer gosafe.Recover("winbg.stop")
		time.Sleep(stopDelay)
		rt.Stop()
	}()
}
