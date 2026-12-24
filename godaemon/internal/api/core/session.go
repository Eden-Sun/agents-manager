package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const healthzDBWait = 2 * time.Second

func init() {
	deps.RouteGroup("/api/session", Group, deps.SelfAuthenticated, ready(getSession))
	deps.RouteGroup("/api/healthz", Group, deps.SelfAuthenticated, ready(getHealthz))
}

func getSession(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if auth.CarriesMachineCredentials(r.Header) {
		writeErr(w, forbidden("user_only"))
		return
	}
	if !access.CallerIsLocal(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "non-local request"})
		return
	}
	token, ok := uiToken()
	if !ok {
		writeErr(w, notWired("ui_token"))
		return
	}
	if rt.Port == 0 {
		writeErr(w, notWired("port"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "port": rt.Port})
}

func uiToken() (string, bool) {
	d := deps.Current()
	if d == nil || d.UIToken == nil {
		return "", false
	}
	token, err := d.UIToken.Current()
	return token, err == nil && token != ""
}

func getHealthz(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	ms, err := probeDB(r.Context(), rt.Store, healthzDBWait)
	if err != nil {
		slog.Error("healthz: database probe failed", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "db_unavailable", "detail": "database unavailable; see the daemon log"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "db_ms": ms})
}

func probeDB(parent context.Context, s *db.CoreStore, wait time.Duration) (int64, error) {
	ctx, cancel := context.WithTimeout(parent, wait)
	defer cancel()
	started := time.Now()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- fmt.Errorf("db probe panicked: %v", v)
			}
		}()
		done <- selectOne(ctx, s)
	}()
	timedOut := fmt.Errorf("no DB connection within %dms", wait.Milliseconds())
	select {
	case err := <-done:
		if errors.Is(err, context.DeadlineExceeded) {
			err = timedOut
		}
		return time.Since(started).Milliseconds(), err
	case <-ctx.Done():
		return 0, timedOut
	}
}

func selectOne(ctx context.Context, s *db.CoreStore) error {
	return s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT 1")
		if err != nil {
			return err
		}
		defer rows.Close()
		var one int64
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return errors.New("SELECT 1 returned no row")
		}
		return rows.Scan(db.StrictDests(&one)...)
	})
}
