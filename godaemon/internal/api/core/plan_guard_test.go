package core

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type fakePlanReader struct{ plan string }

func (f fakePlanReader) PlanForAccount(quota.Identities, string, string, *string) (string, bool) {
	return f.plan, f.plan != ""
}

const restrictedMusePlan = "Muse Code Everyday Usage"

func TestCreateRefusesPlanBlockedMuseModel(t *testing.T) {
	e := newCoreEnv(t)
	e.rt.Quotas = fakePlanReader{plan: restrictedMusePlan}
	_, err := e.add(`{"name":"m1","kind":"muse","model":"muse-wonder-1.0"}`)
	lc := wantLc(t, err, ports.LcBad, "")
	if !strings.Contains(lc.Message, "目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0") {
		t.Fatalf("refusal must name the plan and model: %q", lc.Message)
	}
	if len(e.cfg.bots) != 0 {
		t.Fatal("a refused create must leave nothing")
	}
	if _, err := e.add(`{"name":"m2","kind":"muse","model":"muse-ember-1.1"}`); err != nil {
		t.Fatalf("the allowed model must be created: %v", err)
	}
	if _, err := e.add(`{"name":"m3","kind":"muse"}`); err != nil {
		t.Fatalf("no model set must not be refused: %v", err)
	}
	e.rt.Quotas = nil
	if _, err := e.add(`{"name":"m4","kind":"muse","model":"muse-wonder-1.0"}`); err != nil {
		t.Fatalf("without a plan reading the model must be allowed: %v", err)
	}
}

func TestPatchRefusesPlanBlockedMuseModelOnlyWhenModelOrIdentityChanges(t *testing.T) {
	e := newCoreEnv(t)
	e.create.identities["mu1"] = "muse"
	e.exec("INSERT INTO bots (id,project_id,name,kind,model,hook_token,created_at) VALUES ('bmuse','p1','m1','muse','muse-wonder-1.0','tok',?)", db.Now())
	id := "bmuse"
	e.rt.Quotas = fakePlanReader{plan: restrictedMusePlan}
	patch := func(body string) error {
		_, err := e.call(user, patchBotRoute, "PATCH", "/api/bots/"+id, body)
		return err
	}
	if err := patch(`{"name":"renamed"}`); err != nil {
		t.Fatalf("an unrelated patch must pass even while the model is blocked: %v", err)
	}
	if err := patch(`{"model":"muse-wonder-1.0"}`); err != nil {
		t.Fatalf("re-sending the same model must pass: %v", err)
	}
	lc := wantLc(t, patch(`{"identity":"mu1"}`), ports.LcBad, "")
	if !strings.Contains(lc.Message, "目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0") {
		t.Fatalf("identity change onto a blocking account must be refused: %q", lc.Message)
	}
	if err := patch(`{"model":"muse-ember-1.1"}`); err != nil {
		t.Fatalf("changing to the allowed model must pass: %v", err)
	}
	e.exec("UPDATE bots SET model='muse-ember-1.1' WHERE id='bmuse'")
	lc = wantLc(t, patch(`{"model":"muse-wonder-1.0"}`), ports.LcBad, "")
	if !strings.Contains(lc.Message, "不能用 muse-wonder-1.0") {
		t.Fatalf("changing to a blocked model must be refused: %q", lc.Message)
	}
}

type fakePlanReaderByIdentity struct{ plans map[string]string }

func (f fakePlanReaderByIdentity) PlanForAccount(_ quota.Identities, _, _ string, identity *string) (string, bool) {
	k := ""
	if identity != nil {
		k = *identity
	}
	p := f.plans[k]
	return p, p != ""
}

func TestPatchToDefaultIdentityChecksPlanForBlockedModel(t *testing.T) {
	e := newCoreEnv(t)
	e.create.identities["mu-free"] = "muse"
	e.create.identities["mu-restricted"] = "muse"
	e.exec("INSERT INTO bots (id,project_id,name,kind,model,identity,hook_token,created_at) VALUES ('bfree','p1','m1','muse','muse-wonder-1.0','mu-free','tok',?)", db.Now())
	e.exec("INSERT INTO bots (id,project_id,name,kind,model,identity,hook_token,created_at) VALUES ('brestr','p1','m2','muse','muse-wonder-1.0','mu-restricted','tok',?)", db.Now())

	e.rt.Quotas = fakePlanReaderByIdentity{plans: map[string]string{"": restrictedMusePlan}}
	for _, body := range []string{`{"identity":null}`, `{"identity":""}`} {
		lc := wantLc(t, func() error {
			_, err := e.call(user, patchBotRoute, "PATCH", "/api/bots/bfree", body)
			return err
		}(), ports.LcBad, "")
		if !strings.Contains(lc.Message, "不能用 muse-wonder-1.0") {
			t.Fatalf("going back to the restricted default account must be refused for %s: %q", body, lc.Message)
		}
	}

	e.rt.Quotas = fakePlanReaderByIdentity{plans: map[string]string{"mu-restricted": restrictedMusePlan}}
	if _, err := e.call(user, patchBotRoute, "PATCH", "/api/bots/brestr", `{"identity":null}`); err != nil {
		t.Fatalf("going back to the unrestricted default account must pass: %v", err)
	}
}

func TestCreateAndPatchRefuseBlockedModelInArgs(t *testing.T) {
	e := newCoreEnv(t)
	e.rt.Quotas = fakePlanReader{plan: restrictedMusePlan}
	_, err := e.add(`{"name":"a1","kind":"muse","args":["--model","muse-wonder-1.0"]}`)
	lc := wantLc(t, err, ports.LcBad, "")
	if !strings.Contains(lc.Message, "目前方案（Muse Code Everyday Usage）不能用 muse-wonder-1.0") {
		t.Fatalf("create with a blocked --model in args must be refused: %q", lc.Message)
	}
	if _, err := e.add(`{"name":"a2","kind":"muse","args":["--model=muse-ember-1.1"]}`); err != nil {
		t.Fatalf("create with an allowed --model in args must pass: %v", err)
	}
	e.exec("INSERT INTO bots (id,project_id,name,kind,model,args_json,hook_token,created_at) VALUES ('bmuse','p1','m1','muse',NULL,'[]','tok',?)", db.Now())
	patch := func(body string) error {
		_, err := e.call(user, patchBotRoute, "PATCH", "/api/bots/bmuse", body)
		return err
	}
	lc = wantLc(t, patch(`{"args":["-m","muse-wonder-1.0"]}`), ports.LcBad, "")
	if !strings.Contains(lc.Message, "不能用 muse-wonder-1.0") {
		t.Fatalf("patch setting a blocked --model in args must be refused: %q", lc.Message)
	}
	if err := patch(`{"args":["--model","muse-ember-1.1"]}`); err != nil {
		t.Fatalf("patch setting an allowed --model in args must pass: %v", err)
	}
	e.rt.Quotas = fakePlanReader{plan: restrictedMusePlan}
	e.exec("UPDATE bots SET args_json=? WHERE id='bmuse'", `["--model","muse-wonder-1.0"]`)
	if err := patch(`{"name":"renamed2"}`); err != nil {
		t.Fatalf("an unrelated patch must pass even with blocked stored args: %v", err)
	}
}
