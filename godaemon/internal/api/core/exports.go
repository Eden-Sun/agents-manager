package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func DecodeBody(r *http.Request, v any) error { return decodeBody(r, v) }

func DecodeOptionalBody(r *http.Request, v any) error {
	rej, err := axumjson.ReadOptional(r, v)
	switch {
	case err != nil:
		return errUnreadableBody
	case rej.Status != 0:
		return &bodyRejection{status: rej.Status, message: rej.Message}
	}
	return nil
}

func IsUnreadableBody(err error) bool { return errors.Is(err, errUnreadableBody) }

func WriteResult(w http.ResponseWriter, out map[string]any, err error) {
	if err != nil {
		writeServeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func ValidateRequestID(label, s string) (string, error) { return validateRequestID(label, s) }

func Detach(ctx context.Context, tasks ports.BgTasks, key string, work func(context.Context) (map[string]any, error)) (map[string]any, error) {
	return detach(ctx, tasks, key, work)
}

func patchWired(rt *Runtime) bool {
	return rt != nil && rt.Store != nil && rt.Emit != nil && rt.Config != nil && rt.Patching != nil && rt.Creation != nil
}

func RolePatchWired() bool { return patchWired(runtime.Load()) }

func PatchBotRole(ctx context.Context, id string, role, track *string) (map[string]any, error) {
	rt := runtime.Load()
	if !patchWired(rt) {
		return nil, notWired("bots")
	}
	patch := &botPatch{role: &role}
	if track != nil {
		patch.track = &track
	}
	return patchBot(ctx, rt, id, auth.Principal{Kind: auth.User}, patch)
}

func BotChangedPayload(ctx context.Context, id string) map[string]any {
	return buildBotChangedPayload(ctx, runtime.Load(), id)
}
