package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hostPromoter struct{}

func wireHostPromote(c *core, rt *cclass.Runtime) {
	c.hostSvc.promoter = &hostPromoter{}
	rt.Promoter = c.hostSvc.promoter
}

func (*hostPromoter) Promote(context.Context, string, cclass.PromoteRequest) (map[string]any, error) {
	return nil, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{
		"error": "unsupported_on_windows", "reason": "unsupported_on_windows", "feature": "trusted transcript promotion",
	}}
}

func wirePromoteRecovery(*core, *reconcileWorld, string) error { return nil }

func (*core) recoverPromoteIntents(_ context.Context, host string) {
	slog.Info("promote intent recovery skipped: unsupported on Windows", "host", host)
}
