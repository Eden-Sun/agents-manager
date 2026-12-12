package identitysync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestApplyRejectsUnparsedAliasBodies(t *testing.T) {
	for _, body := range []string{
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude $(FAKE_SECRET=unusable)",
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude F'AKE_SECRET'=unusable",
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude FAKE_SECRET+=unusable",
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude $1",
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude # FAKE_SECRET=unusable",
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude --settings {\"auth\":\"FAKE_SECRET\"}",
		"CLAUDE_CONFIG_DIR=$HOME/../FAKE_SECRET claude",
		"CLAUDE_CONFIG_DIR=$HOME/.fixture claude --max-tokens FAKE_SECRET",
	} {
		rig := newSyncRig(t, "alias cc4='"+body+"'\n", &fakeSyncExec{}, nil)
		ctx := context.Background()
		plan, err := rig.svc.Plan(ctx, "m4p")
		if err != nil || len(plan["items"].([]any)) != 1 {
			t.Fatalf("plan did not report the skipped alias: %v", err)
		}
		result, err := rig.svc.Apply(ctx, "m4p", []string{"cc4"}, false)
		if err != nil || !strings.Contains(planJSON(t, result), "alias_contains_credentials") ||
			rig.exec.helperCalls() != 0 || strings.Contains(planJSON(t, plan)+planJSON(t, result)+rig.exec.allOutput(), "FAKE_SECRET") {
			t.Errorf("unparsed alias was not refused cleanly: %v", err)
		}
	}
}

type sealProjection struct {
	cfg   config.Config
	calls int
	err   error
}

func (p *sealProjection) UpdateAndProject(_ context.Context, change func(*config.Config) error) error {
	p.calls++
	if p.err != nil {
		return p.err
	}
	return change(&p.cfg)
}

func TestApplyCommitsConfigOnlyAfterAnExplicitHelperSuccess(t *testing.T) {
	for _, reply := range []string{
		`{"results":[]}`,
		`{"results":[{"name":"cc4","status":"skipped","reason":"already_exists"}]}`,
		`{"results":[{"name":"cc4","status":"created","reason":"alias_contains_credentials"}]}`,
		`{"results":[{"name":"cc4","status":"created"},{"name":"cc4","status":"created"}]}`,
	} {
		rig := newSyncRig(t, "", &fakeSyncExec{helper: reply}, nil)
		p := &sealProjection{}
		rig.svc.d.Projection = p
		rig.svc.d.Config = fakeSyncConfig{identities: []config.IdentityCfg{{Name: "cc4", Kind: "claude", Host: "local"}}}
		doc, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
		if err != nil || p.calls != 0 || (doc != nil && strings.Contains(planJSON(t, doc), `"status":"created"`)) {
			t.Errorf("a rejected result reached config: %d commits, %v", p.calls, err)
		}
	}
}

func TestApplyKeepsConfigWriteErrorsPrivate(t *testing.T) {
	rig := newSyncRig(t, "", &fakeSyncExec{}, nil)
	rig.svc.d.Projection = &sealProjection{err: errors.New("FAKE_SECRET")}
	rig.svc.d.Config = fakeSyncConfig{identities: []config.IdentityCfg{{Name: "cc4", Kind: "claude", Host: "local"}}}
	_, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
	if err == nil || strings.Contains(lcReason(t, err), "FAKE_SECRET") || strings.Contains(err.Error(), "FAKE_SECRET") {
		t.Fatalf("configuration failure was not sanitized")
	}
}

func TestConfiguredCredentialsNeverEnterThePlanOrHelper(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, args := range []bool{false, true} {
			rig := newSyncRig(t, "", &fakeSyncExec{}, nil)
			id := config.IdentityCfg{Name: "cc4", Kind: "claude", Host: "local"}
			credentials := &id
			other := config.IdentityCfg{Name: id.Name, Kind: id.Kind, Host: "m4p"}
			if remote {
				credentials = &other
			}
			if args {
				credentials.Args = []string{"--settings", `{"auth":"FAKE_SECRET"}`}
			} else {
				credentials.Env = map[string]string{"OAUTH_TOKEN": "FAKE_SECRET"}
			}
			ids := []config.IdentityCfg{id}
			if remote {
				ids = append(ids, other)
			}
			rig.svc.d.Config = fakeSyncConfig{identities: ids}
			plan, err := rig.svc.Plan(context.Background(), "m4p")
			if err != nil || len(plan["items"].([]any)) != 1 {
				t.Fatalf("plan failed: %v", err)
			}
			result, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
			if err != nil || rig.exec.helperCalls() != 0 ||
				!strings.Contains(planJSON(t, result), "alias_contains_credentials") ||
				strings.Contains(planJSON(t, result)+planJSON(t, plan)+rig.exec.allOutput(), "FAKE_SECRET") {
				t.Fatal("configured credentials reached an output or the helper")
			}
		}
	}
}

func TestApplySkipsCredentialAliasIntroducedAfterTheProbe(t *testing.T) {
	rig := newSyncRig(t, "alias cc4='claude'\n", &fakeSyncExec{
		helper: `{"results":[{"name":"cc4","status":"skipped","reason":"alias_contains_credentials","created_dirs":["FAKE_SECRET"]}]}`,
	}, nil)
	result, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
	if err != nil || !strings.Contains(planJSON(t, result), "身份定義含不安全設定") ||
		strings.Contains(planJSON(t, result)+rig.exec.allOutput(), "FAKE_SECRET") {
		t.Fatal("a helper refusal was not reported privately")
	}
}

func TestApplyRechecksConfigAndGenerationAfterHelper(t *testing.T) {
	for _, changedHost := range []bool{false, true} {
		exec := &fakeSyncExec{}
		rig := newSyncRig(t, "", exec, nil)
		host := hostauth.New(rig.home, hostauth.Hooks{})
		host.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "unused"}})
		rig.svc.d.Hosts = host
		existing := config.IdentityCfg{Name: "cc4", Kind: "claude", Host: "m4p", Env: map[string]string{"TOKEN": "FAKE_SECRET"}}
		p := &sealProjection{}
		exec.onHelper = func() {
			if changedHost {
				host.Apply([]hosts.HostCfg{{Name: "m4p", SSH: "different-unused"}})
			} else {
				p.cfg.Identities = append(p.cfg.Identities, existing)
			}
		}
		rig.svc.d.Projection = p
		rig.svc.d.Config = fakeSyncConfig{identities: []config.IdentityCfg{{Name: "cc4", Kind: "claude", Host: "local"}}}
		published := false
		rig.svc.d.HostChanged = func(context.Context, ports.HostFence) { published = true }
		result, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
		if err != nil || published {
			t.Fatalf("a stale result was published: %v", err)
		}
		want := "alias_contains_credentials"
		if changedHost {
			want = "host_changed"
		}
		if !strings.Contains(planJSON(t, result), want) || strings.Contains(planJSON(t, result)+exec.allOutput(), "FAKE_SECRET") {
			t.Fatal("the new host or identity was not preserved")
		}
	}
}

func TestCachedShellRefusalTakesPriorityOverSafeConfig(t *testing.T) {
	rig := newSyncRig(t, "", &fakeSyncExec{}, nil)
	auth := hostauth.New(rig.home, hostauth.Hooks{})
	ctx := context.Background()
	local, err := auth.Fence(ctx, "local")
	if err != nil || local == nil {
		t.Fatalf("local fence: %v", err)
	}
	if !rig.svc.d.Tools.Publish(ctx, auth, "local", tools.HostTools{UnsyncableAliases: []string{"cc4"}}, *local) {
		t.Fatal("cache publication failed")
	}
	rig.svc.d.Config = fakeSyncConfig{identities: []config.IdentityCfg{{Name: "cc4", Kind: "claude", Host: "local"}}}
	plan, err := rig.svc.Plan(ctx, "m4p")
	if err != nil || !strings.Contains(planJSON(t, plan), "身份定義含不安全設定") {
		t.Fatalf("cached refusal was lost: %v", err)
	}
	result, err := rig.svc.Apply(ctx, "m4p", []string{"cc4"}, false)
	if err != nil || !strings.Contains(planJSON(t, result), "alias_contains_credentials") || rig.exec.helperCalls() != 0 {
		t.Fatalf("cached refusal was lost during apply: %v", err)
	}
}

func TestApplyKeepsRemoteStderrOutOfResponsesAndLogs(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	exec := &fakeSyncExec{helperRC: 23, helperStderr: "FAKE_SECRET"}
	rig := newSyncRig(t, "alias cc4='claude'\n", exec, nil)
	_, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
	if err == nil || !strings.Contains(err.Error(), "23") ||
		strings.Contains(err.Error()+logs.String()+exec.allOutput(), "FAKE_SECRET") {
		t.Fatalf("the helper error was not sanitized")
	}
}

func (f *fakeSyncExec) allOutput() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var got strings.Builder
	for i, command := range f.cmds {
		got.WriteString(command)
		got.WriteByte('\n')
		got.Write(f.stdins[i])
		got.WriteByte('\n')
	}
	return got.String()
}

func planJSON(t *testing.T, doc map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
