package identitysync

import (
	"context"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/idalias"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCredentialAliasesAreBlockedWithoutRetainingValues(t *testing.T) {
	for _, tc := range []struct{ body, name string }{
		{"CLAUDE_CODE_OAUTH_TOKEN=FAKE_VALUE CLAUDE_CONFIG_DIR=$HOME/.claude-x claude", "CLAUDE_CODE_OAUTH_TOKEN"},
		{"CLAUDE_CONFIG_DIR=$HOME/.x api_secret=FAKE_VALUE claude", "api_secret"},
		{"env API_KEY=FAKE_VALUE claude", "API_KEY"},
		{"export PASSWORD=FAKE_VALUE; claude", "PASSWORD"},
		{"export AUTH=\"FAKE_VALUE\" && claude", "AUTH"},
		{"claude --api-key FAKE_VALUE", "--api-key"},
		{"claude --token=FAKE_VALUE", "--token"},
		{`claude "--token=FAKE_VALUE"`, "--token"},
		{`env "API_KEY=FAKE_VALUE" claude`, "API_KEY"},
		{`env API\_KEY=FAKE_VALUE claude`, "API_KEY"},
		{"KEYMAP=FAKE_VALUE claude", "KEYMAP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed := parseSyncAliases("AM_ALIAS alias cc3='"+tc.body+"'\n", "/home/example")
			if len(parsed) != 1 || parsed[0].blocked != idalias.Blocked || parsed[0].line != "" || strings.Contains(fmt.Sprintf("%+v", parsed), "FAKE_VALUE") {
				t.Fatalf("unsafe parse: %+v", parsed)
			}
		})
	}
}

func TestBlockedAliasesDoNotAffectOtherCandidatesOrLeakFromTheRemote(t *testing.T) {
	local := parseSyncAliases("AM_ALIAS alias cc3='TOKEN=FAKE_VALUE claude'\nAM_ALIAS alias cc2='claude'\n", "/home/example")
	if len(local) != 2 || local[0].line != "alias cc2='claude'" {
		t.Fatalf("safe alias changed: %+v", local)
	}
	safe := candidate{name: "cc2", kind: "claude", source: "shell", env: map[string]string{}, rawAlias: local[0].line}
	blocked := candidate{name: "cc3", kind: "claude", source: "shell", env: map[string]string{}, blocked: local[1].blocked}
	b := batch{local: []candidate{safe, blocked}}
	b.choose([]string{"cc3", "cc2"}, false, func(candidate) bool { return false })
	if len(b.results) != 1 || len(b.writes) != 1 || strings.Contains(fmt.Sprint(b.results, b.writes), "FAKE_VALUE") {
		t.Fatalf("batch: %+v", b)
	}
	remote := parseSyncAliases("AM_ALIAS alias cc2='--token=FAKE_VALUE claude'\n", "/home/example")
	v := compare(safe, remoteState{home: "/home/example", aliases: map[string]aliasIdentity{"cc2": remote[0]}}, nil, "remote")
	if v.status != "different" || v.synced || v.note != idalias.Note || strings.Contains(fmt.Sprint(v), "FAKE_VALUE") {
		t.Fatalf("remote: %+v", v)
	}
	configured := safe
	configured.source = "config"
	v = compare(configured, remoteState{home: "/home/example", aliases: map[string]aliasIdentity{"cc2": remote[0]}}, nil, "remote")
	if v.status != "different" || v.synced {
		t.Fatalf("configured identity ignored blocked remote alias: %+v", v)
	}
}

type credentialConfig struct{}

func (credentialConfig) Get() (config.Config, error) { return config.Config{}, nil }

type credentialHosts struct{}

func (credentialHosts) Names() []string { return []string{"remote"} }
func (credentialHosts) Fence(context.Context, string) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: "remote", Generation: 1}, nil
}
func (credentialHosts) Resolve(string) (hostexec.HostEntry, bool) {
	return hostexec.HostEntry{Generation: 1}, true
}

type credentialExec struct {
	*portstest.FakeHostExecPort
	output string
	inputs []string
	fail   bool
}

func (x *credentialExec) Exec(_ context.Context, _ ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	x.inputs = append(x.inputs, cmd, string(stdin))
	if x.fail {
		return ports.ExecResult{ExitCode: 1, Stderr: "FAKE_VALUE"}, nil
	}
	if stdin == nil {
		return ports.ExecResult{Stdout: x.output}, nil
	}
	return ports.ExecResult{Stdout: `{"results":[{"name":"cc2","status":"created","created_dirs":[]}]}`}, nil
}
func TestPlanAndApplyNeverExposeBlockedLocalOrRemoteAlias(t *testing.T) {
	dir := t.TempDir()
	rc := "alias cc3='TOKEN=FAKE_VALUE claude'\nalias cc2='claude'\n"
	if err := os.WriteFile(filepath.Join(dir, ".bashrc"), []byte(rc), 0600); err != nil {
		t.Fatal(err)
	}
	x := &credentialExec{FakeHostExecPort: portstest.NewFakeHostExecPort(nil), output: "AM_SYNC home /home/example\nAM_SYNC shell bash\nAM_SYNC end\n"}
	s := &Service{d: Deps{Config: credentialConfig{}, Hosts: credentialHosts{}, Exec: x, Tools: tools.NewCache(), LocalEnv: func(k string) string {
		if k == "HOME" {
			return dir
		}
		return ""
	}, ForgetModels: func(string) {}, Emit: func(context.Context, string, map[string]any) {}, HostChanged: func(context.Context, ports.HostFence) {}, SpawnDetect: func(string) {}}, locks: map[string]chan struct{}{}}
	configured := s.localCandidates([]config.IdentityCfg{{Name: "cc3", Kind: "claude", Host: "local"}})
	found := 0
	for _, c := range configured {
		if c.name == "cc3" {
			found++
			if c.blocked != idalias.Blocked {
				t.Fatalf("configured identity bypassed blocked alias: %+v", c)
			}
		}
	}
	if found != 1 {
		t.Fatalf("configured blocked identity count = %d", found)
	}
	plan, err := s.Plan(context.Background(), "remote")
	if err != nil {
		t.Fatal(err)
	}
	items := plan["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("plan: %v", plan)
	}
	var blocked map[string]any
	for _, item := range items {
		row := item.(map[string]any)
		if row["name"] == "cc3" {
			blocked = row
		}
	}
	if blocked == nil || blocked["can_apply"] != false || blocked["alias_line"] != nil || blocked["note"] != idalias.Note {
		t.Fatalf("plan: %v", plan)
	}
	result, err := s.Apply(context.Background(), "remote", []string{"cc3", "cc2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(plan, result, x.inputs), "FAKE_VALUE") || !strings.Contains(fmt.Sprint(result), "alias_contains_credentials") || !strings.Contains(fmt.Sprint(x.inputs), "cc2") {
		t.Fatalf("unsafe output")
	}
	x.output = "AM_SYNC home /home/example\nAM_SYNC shell bash\nAM_ALIAS alias cc2='TOKEN=FAKE_VALUE claude'\nAM_SYNC end\n"
	plan, err = s.Plan(context.Background(), "remote")
	if err != nil || strings.Contains(fmt.Sprint(plan), "FAKE_VALUE") {
		t.Fatalf("remote plan: %v %v", plan, err)
	}
	foundRemote := false
	for _, item := range plan["items"].([]any) {
		row := item.(map[string]any)
		if row["name"] != "cc2" {
			continue
		}
		foundRemote = true
		if row["can_apply"] != false || row["note"] != idalias.Note {
			t.Fatalf("remote conflict: %v", row)
		}
	}
	if !foundRemote {
		t.Fatal("cc2 is missing from the remote conflict plan")
	}
	x.fail = true
	_, err = s.Plan(context.Background(), "remote")
	if err == nil || strings.Contains(err.Error(), "FAKE_VALUE") {
		t.Fatalf("probe error: %v", err)
	}
}
