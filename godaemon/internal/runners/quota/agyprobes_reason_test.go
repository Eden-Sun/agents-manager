package quota

import (
	"context"
	"errors"
	"testing"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
)

func TestAFailedIdentityProbeKeepsItsReasonForTheCaller(t *testing.T) {
	reasonOf := func(err error) string {
		t.Helper()
		var pf ProbeFail
		if !errors.As(err, &pf) || pf.Auth {
			t.Fatalf("not a plain probe failure: %v", err)
		}
		return pf.Reason
	}
	idn := qm.IdentityCfg{Name: "ag1"}
	p, _, _, fences := agyEnv(paneScreen(agyUsageLine, "0"))
	fences.current = false
	if _, err := p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", idn); reasonOf(err) != "superseded" {
		t.Fatal("a host that changed is told apart from a failed probe by its reason", err)
	}
	p, _, _, _ = agyEnv(paneScreen("agy: command not found", "127"))
	if _, err := p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", idn); reasonOf(err) != "exit" {
		t.Fatal(err)
	}
	p, _, _, _ = agyEnv("$ cmd\n" + quotaagy.PaneBegin + "\n")
	if _, err := p.IdentityProbe(context.Background(), "m", remote, "agy", "/home/u", idn); reasonOf(err) != "timeout" {
		t.Fatal(err)
	}
}
