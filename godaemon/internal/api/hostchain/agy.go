package hostchain

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
)

func postAgyInstall(rt *Runtime, r *http.Request) (int, any, error) {
	if err := requireUser(r); err != nil {
		return 0, nil, err
	}
	ctx, host := context.WithoutCancel(r.Context()), r.PathValue("name")
	rt.ClearAttempt(ctx, host, "agy")
	done, err := rt.Agy.Install(ctx, host)
	var ie *agyinstall.InstallError
	switch {
	case err == nil:
		rt.NoteInstalled(ctx, "agy", host, done.To)
		return http.StatusOK, done.JSON(), nil
	case !errors.As(err, &ie):
		return 0, nil, err
	case ie.Kind == agyinstall.UnknownHost:
		return 0, nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	case ie.Kind == agyinstall.Busy:
		return 0, nil, ports.NewLcConflict("agy_install_in_progress", map[string]any{"host": host, "message": ie.Message})
	}
	slog.Warn("agy install failed", "host", host, "reason", ie.Reason, "message", ie.Message)
	return 0, nil, &ports.LcError{Kind: ports.LcUpstream, Message: ie.Reason + ": " + ie.Message}
}
