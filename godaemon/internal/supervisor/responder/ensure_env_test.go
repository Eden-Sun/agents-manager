package responder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type fakeProjector struct {
	entered    chan struct{}
	proceed    chan struct{}
	identities map[string]bool
	picks      []RoleBotPick
	adopted    []string
	err        error
	project    string
	bot        string
}

func (f *fakeProjector) IdentityConfigured(_ context.Context, host, identity string) bool {
	return host == "local" && f.identities[identity]
}

func (f *fakeProjector) CanonicalPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func (f *fakeProjector) MoveBotToProject(_ context.Context, botID, _, _ string) (bool, error) {
	f.adopted = append(f.adopted, botID)
	return false, nil
}

func (f *fakeProjector) EnsureRoleBot(_ context.Context, pick RoleBotPick) (string, string, error) {
	f.picks = append(f.picks, pick)
	if f.entered != nil {
		close(f.entered)
		<-f.proceed
	}
	return f.project, f.bot, f.err
}

const personaDoc = "給人看的前言\n---\n你是 AGM 的協調者。\n"

func envDeps(t *testing.T) (EnvDeps, *fakeProjector, context.Context) {
	t.Helper()
	s, ctx := flowStore(t)
	p := &fakeProjector{identities: map[string]bool{"cc0": true}, project: "p", bot: "resp"}
	return EnvDeps{Store: s, FS: localfs.New(), Projector: p, Emit: func(string, map[string]any) {}, DataDir: t.TempDir(), Port: 7799, PersonaDoc: personaDoc, CLI: []byte("#!/bin/sh\n")}, p, ctx
}

func TestEnsureEnvRefusesAMissingDependencyAndWritesNothing(t *testing.T) {
	d, p, ctx := envDeps(t)
	var typedNil *fakeProjector
	for i, broken := range []func(*EnvDeps){
		func(e *EnvDeps) { e.Projector = nil },
		func(e *EnvDeps) { e.Projector = typedNil },
		func(e *EnvDeps) { e.FS = nil },
		func(e *EnvDeps) { e.Store = nil },
		func(e *EnvDeps) { e.PersonaDoc = "" },
		func(e *EnvDeps) { e.CLI = nil },
		func(e *EnvDeps) { e.DataDir = "" },
		func(e *EnvDeps) { e.Emit = nil },
	} {
		x := d
		broken(&x)
		if _, err := EnsureEnv(ctx, x, EnvRequest{}); !errors.Is(err, ErrUnwired) {
			t.Fatalf("#%d: %v", i, err)
		}
	}
	if len(p.picks) != 0 {
		t.Fatal("未接線不可以動 config")
	}
	if _, err := os.Stat(Dir(d.DataDir)); !os.IsNotExist(err) {
		t.Fatalf("未接線不可以建目錄：%v", err)
	}
}

func TestEnsureEnvRejectsBadFieldsBeforeTouchingAnything(t *testing.T) {
	d, p, ctx := envDeps(t)
	for _, c := range []struct {
		req  EnvRequest
		kind ports.LcErrorKind
	}{
		{EnvRequest{Model: sp("--dangerously-skip-permissions")}, ports.LcBad},
		{EnvRequest{Model: sp("Opus")}, ports.LcBad},
		{EnvRequest{Effort: sp("turbo")}, ports.LcBad},
		{EnvRequest{Identity: sp("cc9")}, ports.LcConflict},
	} {
		_, err := EnsureEnv(ctx, d, c.req)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != c.kind {
			t.Fatalf("%+v：%v", c.req, err)
		}
	}
	_, err := EnsureEnv(ctx, d, EnvRequest{Identity: sp("cc9")})
	var lc *ports.LcError
	if errors.As(err, &lc); lc.Body["reason"] != "identity_missing" || lc.Body["identity"] != "cc9" {
		t.Fatalf("identity_missing：%v", err)
	}
	if len(p.picks) != 0 {
		t.Fatal("欄位不合格不可以動 config")
	}
}

func TestEnsureEnvDeploysTheResponderAndRecordsItsRole(t *testing.T) {
	d, p, ctx := envDeps(t)
	s := d.Store
	patrolDir := filepath.Join(d.DataDir, "supervisor", "AGM")
	if err := os.MkdirAll(patrolDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := EnsureEnv(ctx, d, EnvRequest{Model: sp(" haiku "), Effort: sp("LOW")})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.EvalSymlinks(Dir(d.DataDir))
	if out.ProjectID != "p" || out.BotID != "resp" || out.Deployed.Cwd != Dir(d.DataDir) {
		t.Fatalf("out：%+v", out)
	}
	pick := p.picks[0]
	if pick.Mark != RoleSetupMark || pick.Path != dir || pick.BotName != BotName || pick.Model != "haiku" || pick.Effort != "low" || pick.Identity != "cc0" ||
		pick.Persona != "你是 AGM 的協調者。" || len(pick.ProjectIDs) != 2 || deref(pick.ProjectIDs[0]) != "p" || pick.KnownBot != nil {
		t.Fatalf("pick：%+v", pick)
	}
	persona, _ := os.ReadFile(filepath.Join(Dir(d.DataDir), "persona.md"))
	if string(persona) != "你是 AGM 的協調者。" {
		t.Fatalf("persona.md：%q", persona)
	}
	var rt map[string]any
	raw, _ := os.ReadFile(filepath.Join(Dir(d.DataDir), "runtime.json"))
	if err := serdejson.Unmarshal(raw, &rt); err != nil || rt["role"] != "responder" || rt["self_bot_id"] != "resp" || rt["manager_bot_id"] != "patrol" {
		t.Fatalf("runtime.json：%s %v", raw, err)
	}
	var prt map[string]any
	raw, _ = os.ReadFile(filepath.Join(patrolDir, "runtime.json"))
	if err := serdejson.Unmarshal(raw, &prt); err != nil || prt["responder_bot_id"] != "resp" {
		t.Fatalf("巡檢的 runtime.json 要記下協調者：%s %v", raw, err)
	}
	if st, err := os.Stat(filepath.Join(Dir(d.DataDir), "bin", "agm")); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("bin/agm：%v %v", st, err)
	}
	handoff, _ := os.ReadFile(filepath.Join(Dir(d.DataDir), "handoff.md"))
	if string(handoff) != responderHandoff {
		t.Fatalf("handoff：%q", handoff)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM bots WHERE id='resp' AND cwd=?", dir); n != 1 {
		t.Fatal("bots.cwd 要記協調者自己的目錄")
	}
	r, _ := store.GetRole(ctx, s, store.RoleResponder)
	if deref(r.BotID) != "resp" || deref(r.ProjectID) != "p" || r.Model != "haiku" || r.Effort != "low" || r.PersonaSource == nil || *r.PersonaSource != "embedded" {
		t.Fatalf("role：%+v", r)
	}

	if err := os.WriteFile(filepath.Join(Dir(d.DataDir), "handoff.md"), []byte("寫過了"), 0o644); err != nil {
		t.Fatal(err)
	}
	exec(t, ctx, s, "UPDATE supervisor_roles SET persona_text='使用者改過的人設' WHERE role='responder'")
	if _, err := EnsureEnv(ctx, d, EnvRequest{}); err != nil {
		t.Fatal(err)
	}
	again := p.picks[1]
	if deref(again.KnownBot) != "resp" || again.Model != "haiku" || again.Persona != "使用者改過的人設" {
		t.Fatalf("重跑要接著用記下的那一顆、沿用設定、存著的人設優先：%+v", again)
	}
	if len(p.adopted) != 1 || p.adopted[0] != "resp" {
		t.Fatalf("已登記的 bot 要先併回巡檢專案：%v", p.adopted)
	}
	if h, _ := os.ReadFile(filepath.Join(Dir(d.DataDir), "handoff.md")); string(h) != "寫過了" {
		t.Fatal("handoff 已存在就不覆寫")
	}
}

func TestEnsureEnvTurnsANameClashIntoAConflictAndRecordsNothing(t *testing.T) {
	d, p, ctx := envDeps(t)
	p.err = ErrNameTaken
	_, err := EnsureEnv(ctx, d, EnvRequest{})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "name_taken" || lc.Body["name"] != BotName {
		t.Fatalf("name_taken：%v", err)
	}
	if r, _ := store.GetRole(ctx, d.Store, store.RoleResponder); r.BotID != nil {
		t.Fatal("撞名不登記")
	}
	if _, err := os.Stat(filepath.Join(Dir(d.DataDir), "runtime.json")); !os.IsNotExist(err) {
		t.Fatal("撞名不部署")
	}
}

func TestEnsureEnvWaitsForAnInFlightIdentityDeleteThenReportsItMissing(t *testing.T) {
	d, p, ctx := envDeps(t)
	release := identityfence.Exclusive("local", "claude", "cc0")
	result := make(chan error, 1)
	go func() {
		_, err := EnsureEnv(ctx, d, EnvRequest{})
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("刪除還沒完成：建立要等，卻回了 %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	p.identities = map[string]bool{}
	release()
	err := <-result
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "identity_missing" || len(p.picks) != 0 {
		t.Fatalf("身份已刪：%v picks=%d", err, len(p.picks))
	}
}

func TestAnIdentityDeleteWaitsUntilEnsureEnvHasFinishedWriting(t *testing.T) {
	d, p, ctx := envDeps(t)
	p.entered, p.proceed = make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := EnsureEnv(ctx, d, EnvRequest{})
		result <- err
	}()
	<-p.entered
	deleted := make(chan struct{})
	go func() {
		identityfence.Exclusive("local", "claude", "cc0")()
		close(deleted)
	}()
	select {
	case <-deleted:
		t.Fatal("ensure_env 寫到一半：刪除身份要等它整個做完（Rust 把 admit 持到函式結束，#2002）")
	case <-time.After(150 * time.Millisecond):
	}
	close(p.proceed)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	select {
	case <-deleted:
	case <-time.After(2 * time.Second):
		t.Fatal("ensure_env 結束後刪除要拿得到鎖")
	}
}

func TestMergeIntoManagerProjectRefusesAnEmptyDataDir(t *testing.T) {
	d, p, ctx := envDeps(t)
	d.DataDir = ""
	if _, err := MergeIntoManagerProject(ctx, d); !errors.Is(err, ErrUnwired) {
		t.Fatalf("an empty data dir is unwired: %v", err)
	}
	if len(p.picks) != 0 {
		t.Fatal("未接線不可以動 config")
	}
}
