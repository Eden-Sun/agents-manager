package hostidentity

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestAnAgmBotCannotCreateAnIdentityThatTurnsOnClaudeInChrome(t *testing.T) {
	rig := h13NewRig(t, `INSERT INTO projects (id,path,label,created_at) VALUES ('p1','/p','p','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('agm','p1','AGM','claude','t','t');`, nil)
	ctx := context.Background()
	if _, err := store.GetOrInit(ctx, rig.rt.Store); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, rig.rt.Store, "agm", "p1", "/tmp"); err != nil {
		t.Fatal(err)
	}
	create := func(p auth.Principal, extra string) error {
		r := httptest.NewRequest("POST", "/api/identities", strings.NewReader(`{"name":"ccx","kind":"claude",`+extra+`}`))
		r.Header.Set("Content-Type", "application/json")
		_, err := rig.rt.createIdentity(ctx, r, p)
		return err
	}
	agm := auth.Principal{Kind: auth.Bot, BotID: "agm"}
	for _, extra := range []string{`"env":{},"args":["--chrome"]`, `"env":{"CLAUDE_CODE_ENABLE_CFC":"1"},"args":[]`} {
		var lc *ports.LcError
		if err := create(agm, extra); !errors.As(err, &lc) || lc.Kind != ports.LcForbidden || lc.Body["reason"] != "claude_chrome_user_only" {
			t.Fatalf("%s: %v", extra, err)
		}
	}
	if err := create(agm, `"env":{},"args":["-x"]`); err != nil {
		t.Fatal(err)
	}
}
