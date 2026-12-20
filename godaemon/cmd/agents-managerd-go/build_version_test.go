package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	apideploy "github.com/Eden-Sun/agents-manager/godaemon/internal/api/deploy"
	apiledger "github.com/Eden-Sun/agents-manager/godaemon/internal/api/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/buildid"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywait"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func withInjectedBuild(t *testing.T, rev, modified string) {
	t.Helper()
	oldRev, oldMod := buildid.Revision, buildid.Modified
	buildid.Revision, buildid.Modified = rev, modified
	t.Cleanup(func() {
		buildid.Revision, buildid.Modified = oldRev, oldMod
	})
}

type fakeDeployGit struct {
	live   string
	target string
}

func (g fakeDeployGit) Run(_ context.Context, _ string, args ...string) (deploynow.Output, error) {
	switch args[0] {
	case "rev-parse":
		rev := strings.TrimSuffix(args[len(args)-1], "^{commit}")
		switch {
		case rev == "origin/main":
			return deploynow.Output{Stdout: []byte(g.target + "\n"), Exited: true}, nil
		case strings.HasPrefix(g.live, rev):
			return deploynow.Output{Stdout: []byte(g.live + "\n"), Exited: true}, nil
		case strings.HasPrefix(g.target, rev):
			return deploynow.Output{Stdout: []byte(g.target + "\n"), Exited: true}, nil
		default:
			return deploynow.Output{Code: 1, Exited: true}, nil
		}
	case "rev-list":
		return deploynow.Output{Stdout: []byte("1\n"), Exited: true}, nil
	case "diff":
		return deploynow.Output{Code: 1, Exited: true}, nil
	case "log":
		return deploynow.Output{Stdout: []byte(g.target[:7] + "\x1fnext\n"), Exited: true}, nil
	case "merge-base":
		return deploynow.Output{Exited: true}, nil
	default:
		return deploynow.Output{}, errors.New("unexpected git subcommand")
	}
}

type okDeployActions struct{}

func (okDeployActions) Kick(context.Context) error { return nil }

func (okDeployActions) FetchMain(context.Context, string) error { return nil }

func (okDeployActions) WriteRequest(_ context.Context, path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

func (okDeployActions) RemoveRequest(_ context.Context, path string) error {
	return os.Remove(path)
}

func TestVersionFlagPrintsInjectedRevisionAndMarksDirty(t *testing.T) {
	if !versionRequested([]string{"--version"}) || !versionRequested([]string{"-V"}) || versionRequested([]string{"--live"}) {
		t.Fatal("versionRequested mismatch")
	}
	const full = "0123456789abcdef0123456789abcdef01234567"
	withInjectedBuild(t, full, "false")
	var clean bytes.Buffer
	printVersion(&clean)
	fields := strings.Fields(clean.String())
	if len(fields) != 3 || fields[0] != "agents-managerd-go" || fields[2] != full {
		t.Fatalf("clean version output = %q", clean.String())
	}

	withInjectedBuild(t, full, "true")
	var dirty bytes.Buffer
	printVersion(&dirty)
	fields = strings.Fields(dirty.String())
	if len(fields) != 3 || fields[2] != full+"-dirty" {
		t.Fatalf("dirty version output = %q", dirty.String())
	}
}

func TestInjectedBuildIDFeedsDeployNowDeployWaitAndLastDeploy(t *testing.T) {
	const (
		liveFull   = "1111111111111111111111111111111111111111"
		targetFull = "2222222222222222222222222222222222222222"
	)
	withInjectedBuild(t, liveFull, "false")
	c := shadowCore(t, nil)
	if c.deploy.now.LiveSHA != liveFull[:buildShortSHALen] {
		t.Fatalf("deploynow LiveSHA = %q, want %q", c.deploy.now.LiveSHA, liveFull[:buildShortSHALen])
	}
	if c.deploy.wait.RunningSHA != liveFull[:buildShortSHALen] {
		t.Fatalf("deploywait RunningSHA = %q, want %q", c.deploy.wait.RunningSHA, liveFull[:buildShortSHALen])
	}
	ld := c.sup.w.Deploy.JSON()
	if ld["sha_full"] != liveFull || ld["sha"] != liveFull[:buildShortSHALen] || ld["dirty"] != false {
		t.Fatalf("last_deploy = %+v", ld)
	}

	agmBin := filepath.Join(deploynow.AgmDir(c.shadowRoot), "bin")
	if err := os.MkdirAll(agmBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agmBin, "daemon-update-kick.sh"), []byte("#!/bin/sh\n# "+deploynow.RequestFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.deploy.now.Git = fakeDeployGit{live: liveFull, target: targetFull}
	c.deploy.now.Actions = okDeployActions{}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "godaemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "godaemon", "go.mod"), []byte("module test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.deploy.now.Exe = func() string { return filepath.Join(repo, "agents-managerd-go") }

	if got := deploynow.RepoDir(c.deploy.now.Exe()); got != repo {
		t.Fatalf("deploy root = %s, want %s", got, repo)
	}
	out, err := c.deploy.now.Start(context.Background(), nil)
	if err != nil {
		t.Fatalf("deploynow.Start failed: %v", err)
	}
	if out["live_sha"] != liveFull[:buildShortSHALen] || out["sha"] != targetFull {
		t.Fatalf("deploynow.Start out = %+v", out)
	}

	rawWait, err := serdejson.Marshal(deploywait.Wait{
		ID: "w1", Owner: "daemon-update-kick", Commit: liveFull, Phase: deploywait.PhaseSwapping,
		Since: "2026-12-01T00:00:00.000Z", LastAttemptAt: "2026-12-01T00:00:00.000Z",
		Blockers: []deploywait.Blocker{}, SwapAnnouncedAt: map[string]string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.shadowRoot, deploywait.File), rawWait, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.deploy.wait.Startup(context.Background()); err != nil {
		t.Fatal(err)
	}
	savedRaw, err := os.ReadFile(filepath.Join(c.shadowRoot, deploywait.File))
	if err != nil {
		t.Fatal(err)
	}
	var saved deploywait.Wait
	if err := json.Unmarshal(savedRaw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Phase != deploywait.PhaseDone {
		t.Fatalf("deploywait phase after restart = %q, want %q", saved.Phase, deploywait.PhaseDone)
	}

	withInjectedBuild(t, buildid.Unknown, "false")
	cUnknown := shadowCore(t, nil)
	cUnknown.deploy.now.Git = fakeDeployGit{live: liveFull, target: targetFull}
	if err := os.MkdirAll(filepath.Join(deploynow.AgmDir(cUnknown.shadowRoot), "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deploynow.AgmDir(cUnknown.shadowRoot), deploynow.KickScript), []byte("#!/bin/sh\n# "+deploynow.RequestFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := cUnknown.deploy.now.Start(context.Background(), nil); err == nil {
		t.Fatal("unknown build must be refused")
	} else {
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Body["reason"] != "status_unknown" {
			t.Fatalf("unknown build error = %v", err)
		}
	}
	if ldUnknown := cUnknown.sup.w.Deploy.JSON(); ldUnknown["dirty"] != true || ldUnknown["sha_full"] != buildid.Unknown {
		t.Fatalf("unknown last_deploy = %+v", ldUnknown)
	}
	_ = apideploy.RouteNow
}

type ledgerLiveRuntimeMeta struct {
	*portstest.FakeRuntimeMeta
	exe string
}

func (m ledgerLiveRuntimeMeta) PortMode() ports.Mode { return ports.ModeLive }

func (m ledgerLiveRuntimeMeta) ExePath() string { return m.exe }

func TestInjectedBuildIDFeedsLedgerDeployStateInLiveAssembly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake git exec expectations use POSIX paths and shell quoting; no Windows equivalent")
	}
	const liveFull = "aabbccdd00000000000000000000000000000000"
	dir, conn := testdb.Fresh(t, `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/repo','fixture','t');
INSERT INTO ledger_items(id,project_id,code_no,ordinal,title,status,deliverable,created_at,updated_at)
VALUES('answer','p',1,0,'fixture','answered','commit 123abcd','t','t');`)
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	exec.SetExecResult("exec env GIT_TERMINAL_PROMPT=0 git -C '/repo' 'rev-parse' '--verify' '--quiet' '123abcd^{commit}'", ports.ExecResult{Stdout: "123abcd000000000000000000000000000000000\n"})
	exec.SetExecResult("exec env GIT_TERMINAL_PROMPT=0 git -C '/repo' 'merge-base' '--is-ancestor' '123abcd000000000000000000000000000000000' '"+liveFull+"'", ports.ExecResult{ExitCode: 0})
	fs := portstest.NewFakeLocalFS(nil)
	fs.Mkdir("/repo/.git")
	fs.Seed("/repo/godaemon/go.mod", nil, 0o600)
	meta := ledgerLiveRuntimeMeta{FakeRuntimeMeta: portstest.NewFakeRuntimeMeta(dir), exe: "/repo/agents-managerd-go"}
	c := &core{
		rt: ports.RuntimeSet{
			Mode: ports.ModeLive, LocalFS: fs,
			HostExec: ledgerLiveExec{exec}, RuntimeMeta: meta,
		},
		hosts: hostsWiring{auth: hostauth.New(dir, hostauth.Hooks{})},
	}
	t.Cleanup(apiledger.ResetDeploy)
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "ledger")
	deps.Configure(deps.Deps{DB: conn, UIToken: auth.Fixed(coreRouteToken), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
	})})
	h := routes.Handler(http.NotFoundHandler())

	withInjectedBuild(t, liveFull, "false")
	if err := wireLedgerDeploy(c); err != nil {
		t.Fatal(err)
	}
	body := w7JSON(t, w7Call(h, http.MethodGet, "/api/projects/p/ledger", ""), http.StatusOK)
	items := body["items"].([]any)
	if got := items[0].(map[string]any)["deploy_state"]; got != "live" {
		t.Fatalf("deploy_state = %v, want live", got)
	}

	withInjectedBuild(t, buildid.Unknown, "false")
	if err := wireLedgerDeploy(c); err != nil {
		t.Fatal(err)
	}
	bodyUnknown := w7JSON(t, w7Call(h, http.MethodGet, "/api/projects/p/ledger", ""), http.StatusOK)
	itemsUnknown := bodyUnknown["items"].([]any)
	if _, present := itemsUnknown[0].(map[string]any)["deploy_state"]; present {
		t.Fatalf("unknown build must omit deploy_state: %+v", itemsUnknown[0])
	}
}

func TestLiveGoBuildInputs(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	c.state.Startup.SetReady(true)
	token, err := os.ReadFile(filepath.Join(opts.dataDir, "ui-token"))
	if err != nil {
		t.Fatal(err)
	}
	code, data := daemonCall(t, c.liveHandler(fstest.MapFS{}), "GET", "/api/supervisor/build-inputs", map[string]string{"X-AM-Token": strings.TrimSpace(string(token))}, nil)
	paths, _ := data["paths"].([]any)
	if code != 200 || !slices.Contains(paths, any("godaemon")) || !slices.Contains(paths, any("web")) {
		t.Fatalf("build inputs: %d %v", code, paths)
	}
}
