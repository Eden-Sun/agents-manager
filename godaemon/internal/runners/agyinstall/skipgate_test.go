package agyinstall

import (
	"context"
	"testing"
)

func TestInstallRefusesDisabledKind(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newInstallFixture(t, 1)
	svc.d.KindDisabled = func(context.Context, string, string) bool { return true }
	_, err := svc.Install(context.Background(), "local")
	requireFailedInstall(t, err, "kind_disabled")
}
