package runwire

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestL24SpecifiedIdentityMissingOnHostRefusesStart(t *testing.T) {
	e := newEnv(t)
	r := build(t, e)
	cc9 := "cc9"
	ids := []tools.Identity{{Name: "cc1"}, {Name: "cc2"}}
	x := l23Extras(t, r, nil, ids)
	if _, _, err := x.identities(e.ctx, db.Bot{ID: "b", Identity: &cc9}, LocalHost); err == nil || !strings.Contains(err.Error(), "讀不到，不啟動") || !strings.Contains(err.Error(), "cc9") {
		t.Fatalf("a specified identity the host cannot resolve must refuse the start: %v", err)
	}
	cc1 := "cc1"
	got, _, err := x.identities(e.ctx, db.Bot{ID: "b", Identity: &cc1}, LocalHost)
	if err != nil || len(got) != 2 {
		t.Fatalf("a resolvable identity passes: %v %v", got, err)
	}
	if _, _, err := x.identities(e.ctx, db.Bot{ID: "b"}, LocalHost); err != nil {
		t.Fatalf("no specified identity never refuses: %v", err)
	}
	x2 := l23Extras(t, r, nil, nil)
	if _, _, err := x2.identities(e.ctx, db.Bot{ID: "b", Identity: &cc9}, LocalHost); err == nil {
		t.Fatal("an empty host identity list must refuse a specified identity")
	}
}
