package hostcrud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

func baseHost(name, ssh string) config.HostCfg {
	return config.HostCfg{Name: name, SSH: ssh, SSHPort: 22, HerdrSession: "agents-manager"}
}

func TestChangingSSHIdentityOptionsIsAHostRepoint(t *testing.T) {
	old := config.HostCfg{Name: "build-box", SSH: "build-box", SSHPort: 22, SSHOpts: []string{"-o", "User=alice", "-i", "/keys/alice"}, HerdrSession: "agents-manager"}
	changedUser := old
	changedUser.SSHOpts = slices.Clone(old.SSHOpts)
	changedUser.SSHOpts[1] = "User=bob"
	if !repointsHost(old, changedUser) {
		t.Fatal("SSH User changes the pane authority")
	}
	changedKey := old
	changedKey.SSHOpts = slices.Clone(old.SSHOpts)
	changedKey.SSHOpts[3] = "/keys/bob"
	if !repointsHost(old, changedKey) {
		t.Fatal("IdentityFile can select another remote account")
	}
	cosmetic := old
	cosmetic.RemotePath = "/opt/bin"
	cosmetic.SharedSession = true
	if repointsHost(old, cosmetic) {
		t.Fatal("remote_path and shared_session are not a repoint")
	}
	for _, c := range []func(*config.HostCfg){
		func(h *config.HostCfg) { h.SSH = "other" },
		func(h *config.HostCfg) { h.SSHPort = 2222 },
		func(h *config.HostCfg) { h.HerdrSession = "s2" },
	} {
		n := old
		n.SSHOpts = slices.Clone(old.SSHOpts)
		c(&n)
		if !repointsHost(old, n) {
			t.Fatalf("%+v must be a repoint", n)
		}
	}
}

func TestAHostTargetCannotSmuggleAnSSHOptionOrAPath(t *testing.T) {
	for _, ok := range []string{"mac_builder@100.64.0.2", "build-box", "ssh-alias", "user@host.example.com", "[::1]", "10.0.0.5"} {
		if p := HostTargetProblem(ok, "agents-manager"); p != "" {
			t.Fatalf("%q: %s", ok, p)
		}
	}
	for _, bad := range []string{"-oProxyCommand=touch /tmp/pwned", "-F/tmp/evil", "host name", "host\nname", "ho\tst", "a\x00b", "", "a b", "a b", "a\u0085b", "me@-oProxyCommand=true"} {
		if HostTargetProblem(bad, "agents-manager") == "" {
			t.Fatalf("%q must be refused", bad)
		}
	}
	for _, ok := range []string{"agents-manager", "am_v40", "Session.1", strings.Repeat("a", 64)} {
		if p := HostTargetProblem("box", ok); p != "" {
			t.Fatalf("%q: %s", ok, p)
		}
	}
	for _, bad := range []string{"../../etc", "a/b", "-x", ".hidden", "a b", "a;b", "a\"b", "<x>", "a&b", "x\ny", "", strings.Repeat("a", 65), "é"} {
		if HostTargetProblem("box", bad) == "" {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestCreateHostRefusesBadInputBeforeTouchingConfig(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		body, msg string
	}{
		{`{"name":"evil2","ssh":"me@10.0.0.9","ssh_opts":["-o","ProxyCommand=touch /tmp/pwned"]}`, "ssh_opts"},
		{`{"name":"evil1","ssh":"-oProxyCommand=true"}`, "ssh target must be a host"},
		{`{"name":"local","ssh":"me@10.0.0.9"}`, "`local` is reserved for this machine"},
		{`{"name":"Bad_Name","ssh":"me@10.0.0.9"}`, "host name must match [a-z][a-z0-9_-]{0,31}"},
		{`{"name":"blank","ssh":"   "}`, "ssh target must not be empty"},
		{`{"name":"sess","ssh":"box","herdr_session":"../x"}`, "herdr_session must be"},
	}
	for _, c := range cases {
		got := h.create(c.body)
		if got.status != http.StatusBadRequest || got.body["error"] != "bad_request" || !strings.Contains(got.body["message"].(string), c.msg) {
			t.Fatalf("%s => %d %s", c.body, got.status, got.raw)
		}
	}
	if c, _ := h.cfg.Get(); len(c.Hosts) != 0 {
		t.Fatalf("nothing may be written: %+v", c.Hosts)
	}
	if len(h.hosts.ops) != 0 || len(h.emitKinds()) != 0 {
		t.Fatal(h.hosts.ops, h.emitKinds())
	}
}

func TestCreateHostRefusesSSHPortZeroBeforeTouchingConfig(t *testing.T) {
	h := newHarness(t)
	got := h.create(`{"name":"port0","ssh":"me@10.0.0.9","ssh_port":0}`)
	if got.status != http.StatusBadRequest || got.body["error"] != "config_invalid" || got.body["config_written"] != false {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if _, ok := h.cfg.host("port0"); ok {
		t.Fatal("nothing may be written")
	}
	if len(h.hosts.ops) != 0 {
		t.Fatal(h.hosts.ops)
	}
}

func TestCreateHostRejectsMalformedBodiesLikeAxum(t *testing.T) {
	h := newHarness(t)
	r := h.do((*Handlers).create, auth.User, http.MethodPost, "/api/hosts", "")
	if r.status != http.StatusUnsupportedMediaType {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	tr := httptest.NewRequest(http.MethodPost, "/api/hosts", strings.NewReader(`{"name":"plain","ssh":"p"}`))
	tr.Header.Set("Content-Type", "text/plain")
	tr = tr.WithContext(context.WithValue(tr.Context(), principalCtx{}, auth.Principal{Kind: auth.User}))
	tw := httptest.NewRecorder()
	serve((*Handlers).create).ServeHTTP(tw, tr)
	if tw.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain must be 415: %d %s", tw.Code, tw.Body)
	}
	if _, ok := h.cfg.host("plain"); ok {
		t.Fatal("nothing may be written")
	}
	if r := h.create(`{"name":`); r.status != http.StatusBadRequest || r.body["message"] != "Failed to parse the request body as JSON: name: EOF while parsing a value at line 1 column 8" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := h.create(`{"name":"x"}`); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("missing ssh must be 422: %d %s", r.status, r.raw)
	}
}

func TestCreateHostAddsConnectsAndAnnounces(t *testing.T) {
	h := newHarness(t)
	got := h.create(`{"name":"box1","ssh":"me@box1"}`)
	if got.status != http.StatusOK || got.body["name"] != "box1" || got.body["connected"] != true || got.body["error"] != nil {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	stored, ok := h.cfg.host("box1")
	if !ok || stored.SSHPort != 22 || stored.HerdrSession != config.DefaultHerdrSession || stored.SSH != "me@box1" {
		t.Fatalf("%+v", stored)
	}
	if !slices.Equal(h.hosts.ops, []string{"apply:box1", "wait:box1"}) {
		t.Fatal(h.hosts.ops)
	}
	if !slices.Equal(h.emitKinds(), []string{"host_changed"}) {
		t.Fatal(h.emitKinds())
	}
}

func TestCreateHostThatChangesNoConnectionReconnectsInstead(t *testing.T) {
	h := newHarness(t, baseHost("box1", "me@box1"))
	h.hosts.reconnErr = "ssh: refused"
	got := h.create(`{"name":"box1","ssh":"me@box1"}`)
	if got.status != http.StatusOK || got.body["connected"] != false || got.body["error"] != "ssh: refused" {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if !slices.Equal(h.hosts.ops, []string{"apply:", "reconnect:box1"}) {
		t.Fatal(h.hosts.ops)
	}
}

func TestTheSharedSessionFlagIsKeptWhenAHostUpdateOmitsIt(t *testing.T) {
	sh := baseHost("sh1", "sh1.invalid")
	sh.SharedSession = true
	h := newHarness(t, sh)
	if r := h.create(`{"name":"sh1","ssh":"sh1.invalid","herdr_session":"agents-manager"}`); r.status != http.StatusOK {
		t.Fatal(r.raw)
	}
	if got, _ := h.cfg.host("sh1"); !got.SharedSession {
		t.Fatal("omitted shared_session must be kept")
	}
	if r := h.create(`{"name":"sh1","ssh":"sh1.invalid","herdr_session":"agents-manager","shared_session":false}`); r.status != http.StatusOK {
		t.Fatal(r.raw)
	}
	if got, _ := h.cfg.host("sh1"); got.SharedSession {
		t.Fatal("explicit false must clear it")
	}
}

func TestAHostUpdateThatOmitsOptionalFieldsKeepsTheStoredValues(t *testing.T) {
	url := "http://keep1:7788"
	keep := config.HostCfg{Name: "keep1", SSH: "keep1.invalid", SSHPort: 2222, SSHOpts: []string{"-o", "ConnectTimeout=5"}, HerdrSession: "agents-manager", RemotePath: "/opt/homebrew/bin:$HOME/.local/bin", DaemonURL: &url}
	h := newHarness(t, keep)
	if r := h.create(`{"name":"keep1","ssh":"keep1.invalid","herdr_session":"  "}`); r.status != http.StatusOK {
		t.Fatal(r.raw)
	}
	kept, _ := h.cfg.host("keep1")
	if kept.RemotePath != keep.RemotePath || kept.SSHPort != 2222 || !slices.Equal(kept.SSHOpts, keep.SSHOpts) || kept.HerdrSession != "agents-manager" || kept.DaemonURL == nil || *kept.DaemonURL != url {
		t.Fatalf("%+v", kept)
	}
	if r := h.create(`{"name":"keep1","ssh":"keep1.invalid","ssh_port":22,"ssh_opts":[],"remote_path":""}`, "confirm=repoint"); r.status != http.StatusOK {
		t.Fatal(r.raw)
	}
	cleared, _ := h.cfg.host("keep1")
	if cleared.SSHPort != 22 || cleared.RemotePath != "" || len(cleared.SSHOpts) != 0 {
		t.Fatalf("explicit values win: %+v", cleared)
	}
}

func TestRepointingAHostInUseNeedsConfirmation(t *testing.T) {
	h := newHarness(t, baseHost("zz92", "old-box"))
	h.exec(`INSERT INTO projects(id,path,label,host,created_at) VALUES('01PROJZZ92','/srv/work','work','zz92','t')`)
	got := h.create(`{"name":"zz92","ssh":"new-box"}`)
	if got.status != http.StatusConflict || got.body["error"] != "conflict" || got.body["reason"] != "host_repoint_in_use" || got.body["host"] != "zz92" {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	projects := got.body["projects"].([]any)
	if len(projects) != 1 || projects[0].(map[string]any)["id"] != "01PROJZZ92" || projects[0].(map[string]any)["label"] != "work" {
		t.Fatal(got.raw)
	}
	if got.body["from"].(map[string]any)["ssh"] != "old-box" || got.body["to"].(map[string]any)["ssh"] != "new-box" || got.body["hint"] != repointHint {
		t.Fatal(got.raw)
	}
	if bots, ok := got.body["bot_ids"].([]any); !ok || len(bots) != 0 {
		t.Fatal(got.raw)
	}
	if after, _ := h.cfg.host("zz92"); after.SSH != "old-box" {
		t.Fatal("a refused repoint must not reach config")
	}
	if r := h.create(`{"name":"zz92","ssh":"old-box","remote_path":"/opt/bin"}`); r.status != http.StatusOK {
		t.Fatalf("cosmetic edits are not a repoint: %s", r.raw)
	}
	if after, _ := h.cfg.host("zz92"); after.SSH != "old-box" || after.RemotePath != "/opt/bin" {
		t.Fatalf("%+v", after)
	}
	if r := h.create(`{"name":"zz92","ssh":"new-box"}`, "confirm=yes"); r.status != http.StatusConflict {
		t.Fatalf("only confirm=repoint confirms: %s", r.raw)
	}
	if r := h.create(`{"name":"zz92","ssh":"new-box"}`, "confirm=repoint"); r.status != http.StatusOK {
		t.Fatalf("?confirm=repoint is the escape hatch: %s", r.raw)
	}
	if after, _ := h.cfg.host("zz92"); after.SSH != "new-box" {
		t.Fatalf("%+v", after)
	}
}

func TestRepointConfirmationCoversAnActiveOrphanRun(t *testing.T) {
	h := newHarness(t, baseHost("zz92-repoint-orphan", "old-test-target"))
	h.exec(`UPDATE projects SET host='zz92-repoint-orphan', deleted_at='t' WHERE id='p1'`)
	h.exec(`INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('borphan','p1','orphan-run','claude','tok','t')`)
	h.exec(`INSERT INTO runs(id,bot_id,state,started_at) VALUES('r1','borphan','running','t')`)
	got := h.create(`{"name":"zz92-repoint-orphan","ssh":"new-test-target"}`)
	if got.status != http.StatusConflict || got.body["reason"] != "host_repoint_in_use" {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if bots := got.body["bot_ids"].([]any); len(bots) != 1 || bots[0] != "borphan" {
		t.Fatal(got.raw)
	}
	if after, _ := h.cfg.host("zz92-repoint-orphan"); after.SSH != "old-test-target" {
		t.Fatalf("%+v", after)
	}
}

func TestRepointRaceRechecksProjectsInsideTheConfigUpdate(t *testing.T) {
	h := newHarness(t, baseHost("race1", "old-box"))
	c, _ := h.cfg.Get()
	pid := "01CFGRACE"
	host := "race1"
	c.Projects = append(c.Projects, config.ProjectCfg{ID: &pid, Label: "cfg race", Host: &host})
	h.cfg.cfg = c
	got := h.create(`{"name":"race1","ssh":"new-box"}`)
	if got.status != http.StatusConflict || got.body["reason"] != "host_repoint_in_use" {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	projects := got.body["projects"].([]any)
	if len(projects) != 1 || projects[0].(map[string]any)["id"] != pid {
		t.Fatal(got.raw)
	}
	if after, _ := h.cfg.host("race1"); after.SSH != "old-box" {
		t.Fatalf("%+v", after)
	}
	if len(h.hosts.ops) != 0 {
		t.Fatal(h.hosts.ops)
	}
}

func TestDeleteHostRefusesLocalAndLiveProjects(t *testing.T) {
	h := newHarness(t, baseHost("used", "box"))
	if r := h.remove("local"); r.status != http.StatusBadRequest || r.body["message"] != "`local` cannot be removed" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	h.exec(`INSERT INTO projects(id,path,label,host,created_at) VALUES('pu','/srv/u','u','used','t')`)
	r := h.remove("used")
	if r.status != http.StatusConflict || r.body["reason"] != "host still used by projects" || r.body["project_id"] != "pu" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, ok := h.cfg.host("used"); !ok {
		t.Fatal("refused delete must keep the host")
	}
	if len(h.hosts.ops) != 0 {
		t.Fatal(h.hosts.ops)
	}
}

func TestDeleteHostRefusedWhileADeletedBotsRemoteShimIsUnpurged(t *testing.T) {
	h := newHarness(t, baseHost("zz92-cleanup", "unused-test-host"))
	h.exec(`UPDATE projects SET host='zz92-cleanup', deleted_at='t' WHERE id='p1'`)
	h.exec(`INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES('bdel','p1','deleted-on-remote','claude','tok','t','t')`)
	h.exec(`INSERT INTO remote_bot_dir_purges(bot_id,host,purged_at,attempts,last_error,updated_at) VALUES('bdel','zz92-cleanup',NULL,1,'ssh unavailable','t')`)
	r := h.remove("zz92-cleanup")
	if r.status != http.StatusConflict || r.body["reason"] != "host_bot_cleanup_pending" || r.body["host"] != "zz92-cleanup" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if bots := r.body["bot_ids"].([]any); len(bots) != 1 || bots[0] != "bdel" {
		t.Fatal(r.raw)
	}
	if _, ok := h.cfg.host("zz92-cleanup"); !ok {
		t.Fatal("a failed cleanup check must not remove the host config")
	}
	h.shared["zz92-cleanup"] = true
	if r := h.remove("zz92-cleanup"); r.status != http.StatusOK {
		t.Fatalf("a shared host owes no remote purge: %d %s", r.status, r.raw)
	}
}

func TestDeleteHostRefusedForALiveOrphanBotInADeletedProject(t *testing.T) {
	h := newHarness(t, baseHost("zz92-orphan", "unused-test-host"))
	h.exec(`UPDATE projects SET host='zz92-orphan', deleted_at='t' WHERE id='p1'`)
	h.exec(`INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('borphan','p1','orphan-on-remote','claude','tok','t')`)
	h.exec(`INSERT INTO runs(id,bot_id,state,started_at) VALUES('r1','borphan','running','t')`)
	r := h.remove("zz92-orphan")
	if r.status != http.StatusConflict || r.body["reason"] != "host_bot_cleanup_pending" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, ok := h.cfg.host("zz92-orphan"); !ok {
		t.Fatal("host must stay")
	}
}

func TestDeleteHostRechecksProjectsWhileRemovingTheHostConfig(t *testing.T) {
	h := newHarness(t, baseHost("zz92-config-project-race", "unused-test-host"))
	c, _ := h.cfg.Get()
	pid, host := "01CONFIGRACE", "zz92-config-project-race"
	c.Projects = append(c.Projects, config.ProjectCfg{ID: &pid, Label: "config race", Host: &host})
	h.cfg.cfg = c
	r := h.remove(host)
	if r.status != http.StatusConflict || r.body["project_id"] != pid || r.body["reason"] != "host still used by projects" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, ok := h.cfg.host(host); !ok {
		t.Fatal("failed removal must preserve the host config")
	}
	if len(h.hosts.ops) != 0 {
		t.Fatal(h.hosts.ops)
	}
}

func TestDeleteHostRemovesConfigThenConnectionAndAnnounces(t *testing.T) {
	h := newHarness(t, baseHost("gone", "box"))
	r := h.remove("gone")
	if r.status != http.StatusOK || r.raw != "{}" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, ok := h.cfg.host("gone"); ok || h.hosts.has("gone") {
		t.Fatal("host must be gone from config and the pool")
	}
	if !slices.Equal(h.hosts.ops, []string{"remove:gone"}) || !slices.Equal(h.emitKinds(), []string{"project_changed"}) {
		t.Fatal(h.hosts.ops, h.emitKinds())
	}
}

func TestDeletingAHostKeepsAConnectionRecreatedAfterItsConfigRemoval(t *testing.T) {
	h := newHarness(t, baseHost("race2", "old-test-target"))
	waiting := make(chan struct{})
	var once sync.Once
	lockHostConfig = func() {
		if !hostMutation.TryLock() {
			once.Do(func() { close(waiting) })
			hostMutation.Lock()
		}
	}
	t.Cleanup(func() { lockHostConfig = hostMutation.Lock })
	ctx, hooks := racepoint.With(context.Background())
	done := make(chan result, 1)
	hooks.Arm(pointDeleteAfterRemove, "race2", func(context.Context) {
		go func() { done <- h.create(`{"name":"race2","ssh":"new-test-target"}`) }()
		select {
		case <-waiting:
		case r := <-done:
			done <- r
		}
	})
	if r := h.doCtx(ctx, (*Handlers).delete, auth.User, http.MethodDelete, "/api/hosts/race2", "", "name", "race2"); r.status != http.StatusOK {
		t.Fatalf("the in-flight delete itself succeeds: %d %s", r.status, r.raw)
	}
	recreated := <-done
	if recreated.status != http.StatusOK {
		t.Fatalf("a create queued behind the delete can restore the host: %s", recreated.raw)
	}
	if hooks.Hits(pointDeleteAfterRemove, "race2") != 1 {
		t.Fatal("the race point was not reached")
	}
	if got, ok := h.cfg.host("race2"); !ok || got.SSH != "new-test-target" {
		t.Fatalf("%+v", got)
	}
	if !h.hosts.has("race2") {
		t.Fatalf("DELETE must not remove a connection installed by the later create: %v", h.hosts.ops)
	}
	if !slices.Equal(h.hosts.ops[:2], []string{"remove:race2", "apply:race2"}) {
		t.Fatal(h.hosts.ops)
	}
}

func TestCreateHostHitsItsRacePointWhileHoldingTheConfigLock(t *testing.T) {
	h := newHarness(t)
	ctx, hooks := racepoint.With(context.Background())
	held := false
	hooks.Arm(pointCreateAfterApply, "box3", func(context.Context) {
		held = !hostMutation.TryLock()
		if !held {
			hostMutation.Unlock()
		}
	})
	if r := h.doCtx(ctx, (*Handlers).create, auth.User, http.MethodPost, "/api/hosts", `{"name":"box3","ssh":"b3"}`); r.status != http.StatusOK {
		t.Fatal(r.raw)
	}
	if !held || hooks.Hits(pointCreateAfterApply, "box3") != 1 {
		t.Fatal("apply_config must run under the host config lock")
	}
}

func TestCreateHostReportsAVanishedHost(t *testing.T) {
	h := newHarness(t)
	h.hosts.vanish = true
	r := h.create(`{"name":"box4","ssh":"b4"}`)
	if r.status != http.StatusOK || r.body["connected"] != false || r.body["error"] != "host vanished" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestReconnectReportsTheOutcomeAndUnknownHostIs404(t *testing.T) {
	h := newHarness(t, baseHost("box1", "me@box1"))
	r := h.do((*Handlers).reconnect, auth.User, http.MethodPost, "/api/hosts/box1/reconnect", "", "name", "box1")
	if r.status != http.StatusOK || r.body["name"] != "box1" || r.body["connected"] != true || r.body["error"] != nil {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	h.hosts.reconnErr = "boom"
	r = h.do((*Handlers).reconnect, auth.User, http.MethodPost, "/api/hosts/box1/reconnect", "", "name", "box1")
	if r.status != http.StatusOK || r.body["connected"] != false || r.body["error"] != "boom" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = h.do((*Handlers).reconnect, auth.User, http.MethodPost, "/api/hosts/nope/reconnect", "", "name", "nope")
	if r.status != http.StatusNotFound || r.body["error"] != "not_found" || r.body["what"] != "host" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestEveryHostsRouteIsUserOnly(t *testing.T) {
	h := newHarness(t, baseHost("box1", "me@box1"))
	for _, fn := range []func(*Handlers, http.ResponseWriter, *http.Request){(*Handlers).create, (*Handlers).delete, (*Handlers).reconnect, (*Handlers).refreshTools, (*Handlers).baselineBackups, (*Handlers).baselineApply, (*Handlers).baselineRestore} {
		for _, kind := range []auth.Kind{auth.Bot, auth.Service} {
			r := h.do(fn, kind, http.MethodPost, "/api/hosts/box1", `{"name":"x","ssh":"y"}`, "name", "box1")
			if r.status != http.StatusForbidden || r.body["reason"] != "user_only" {
				t.Fatalf("%v => %d %s", kind, r.status, r.raw)
			}
		}
	}
	if _, ok := h.cfg.host("x"); ok || len(h.hosts.ops) != 0 {
		t.Fatal("a refused principal must not reach the handler")
	}
}

func TestUnwiredToolEndpointsSayNotWired(t *testing.T) {
	h := newHarness(t)
	for _, fn := range []func(*Handlers, http.ResponseWriter, *http.Request){(*Handlers).refreshTools, (*Handlers).baselineBackups} {
		r := h.do(fn, auth.User, http.MethodPost, "/x", "", "name", "box1")
		if r.status != http.StatusServiceUnavailable || r.body["reason"] != "not_wired" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
	}
}

func TestCreateHostSerializesTheEmittedPayload(t *testing.T) {
	h := newHarness(t)
	h.create(`{"name":"box9","ssh":"me@box9"}`)
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := mustJSON(h.emits[0].payload); got != `{"connected":true,"error":null,"name":"box9"}` {
		t.Fatal(got)
	}
}
