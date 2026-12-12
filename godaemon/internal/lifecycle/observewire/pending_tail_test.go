package observewire

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const (
	pqSID  = "99b1f189-867f-4f13-87d7-fb9464ef4041"
	pqRoot = "/Users/me/.claude-x"
	pqMark = "---AM-CLAUDE-LOG---"
)

type pqShell struct {
	mu      sync.Mutex
	scripts []string
	reply   func() (string, error)
}

func (*pqShell) PortMode() ports.Mode { return ports.ModeLive }

func (s *pqShell) Exec(_ context.Context, fence ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	s.mu.Lock()
	s.scripts = append(s.scripts, cmd)
	reply := s.reply
	s.mu.Unlock()
	if fence.HostID != "far" {
		return ports.ExecResult{}, errors.New("local exec in a remote test")
	}
	if !strings.Contains(cmd, pqMark) {
		return ports.ExecResult{Stdout: "/Users/me\nAM_SSH_CONNECTION=\n"}, nil
	}
	out, err := reply()
	return ports.ExecResult{Stdout: out}, err
}

func (*pqShell) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("no writes")
}

func (*pqShell) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("no reads")
}

func (s *pqShell) reads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.scripts {
		if strings.Contains(c, pqMark) {
			out = append(out, c)
		}
	}
	return out
}

func (s *pqShell) all() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.scripts, "\n")
}

func pqAsk(id string) string {
	return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"AskUserQuestion","input":{"questions":[{"question":"連線方式？","header":"連線","multiSelect":false,"options":[{"label":"內網 http","description":"流量留在 VPC"},{"label":"公網 https","description":"拿掉白名單"}]}]}}]}}`
}

func pqFound(body string) string {
	return pqMark + "\n" + pqRoot + "/projects/-work/" + pqSID + ".jsonl\n" + body + "\n"
}

func pqRecorded() string { return pqRoot + "/projects/-work/" + pqSID + ".jsonl" }

type pqRig struct {
	*env
	shell *pqShell
	rem   *pendingquestion.Remote
}

func newPQRig(t *testing.T, recorded *string, live string, reply func() (string, error)) *pqRig {
	t.Helper()
	e := newEnv(t)
	e.exec(`INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, env_json) VALUES ('bq','pr','asker','claude','h9','t','{"CLAUDE_CONFIG_DIR":"` + pqRoot + `"}')`)
	e.exec(`INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, herdr_session, native_session_id, transcript_path, started_at, host)
		VALUES ('rq','bq','running','blocked','pq','asker','am',?,?,'t','far')`, pqSID, recorded)
	if live != "" {
		e.herdr.SetAgent(ports.HerdrAgentInfo{Name: "asker", Kind: "claude", PaneID: "pq", AgentSession: &ports.HerdrAgentSession{Value: live}})
	}
	shell := &pqShell{reply: reply}
	e.auth.SetExec(shell)
	deps := NewPendingTailDeps(TranscriptDeps{Clients: e.clients, Roots: e.roots, Homes: e.auth, Exec: shell, Probe: e.probe, Sink: e.sink,
		Messages: e.rec, Loss: e.rec, Queue: e.rec, Nudges: e.rec, Child: e.unported, CacheClock: cacheclock.New(noWindows{}, e.clock), Agy: e.unported})
	return &pqRig{env: e, shell: shell, rem: pendingquestion.NewRemote(deps, appstate.NewBackground())}
}

func (g *pqRig) tail() (string, bool, bool) {
	return g.rem.PendingTail(context.Background(), g.bot("bq"), g.run("rq"), "far")
}

func question(log string, ok bool) string {
	if !ok {
		return ""
	}
	_, input, found := pendingquestion.PendingAskEntry(log)
	if !found {
		return ""
	}
	return input.(map[string]any)["questions"].([]any)[0].(map[string]any)["question"].(string)
}

func reply(s string) func() (string, error) { return func() (string, error) { return s, nil } }

func TestARemoteBotsUnansweredQuestionIsReadOverTheExistingShell(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	log, ok, fresh := g.tail()
	if question(log, ok) != "連線方式？" || !fresh {
		t.Fatalf("%q %v %v", log, ok, fresh)
	}
	reads := g.shell.reads()
	if len(reads) != 1 || !strings.Contains(reads[0], pqRoot) || !strings.Contains(reads[0], pqSID) ||
		!strings.Contains(reads[0], " "+strconv.Itoa(pendingquestion.TailBytes)+" ") || !strings.Contains(reads[0], "os.O_NOFOLLOW") {
		t.Fatalf("%v", reads)
	}
}

func TestConsecutiveRequestsDoNotHitTheRemoteHostEachTime(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	for range 3 {
		if q := question(func() (string, bool) { l, ok, _ := g.tail(); return l, ok }()); q != "連線方式？" {
			t.Fatal(q)
		}
	}
	if n := len(g.shell.reads()); n != 1 {
		t.Fatal(n)
	}
}

func TestARecordedPathOutsideTheRootsThatNamesTheLiveSessionIsNullAndNeverRead(t *testing.T) {
	for _, forged := range []string{
		"/Users/me/.claude-other/projects/-work/" + pqSID + ".jsonl",
		pqRoot + "/projects/../../.claude-other/projects/-work/" + pqSID + ".jsonl",
		pqRoot + "/projects/-work/" + pqSID + ".txt",
		pqRoot + "/other/" + pqSID + ".jsonl",
	} {
		g := newPQRig(t, &forged, pqSID, reply(pqFound(pqAsk("toolu_1"))))
		if log, ok, _ := g.tail(); ok || log != "" || len(g.shell.reads()) != 0 || strings.Contains(g.shell.all(), forged) {
			t.Fatalf("%s: %q %v reads=%d", forged, log, ok, len(g.shell.reads()))
		}
	}
}

func TestARecordedPathNamingAnotherSessionIsIgnoredAndOnlyTheLiveSessionUnderTheRootsIsRead(t *testing.T) {
	for _, forged := range []string{"/etc/passwd", pqRoot + "/projects/-work/00000000-0000-4000-8000-000000000000.jsonl"} {
		g := newPQRig(t, &forged, pqSID, reply(pqFound(pqAsk("toolu_1"))))
		if q := question(func() (string, bool) { l, ok, _ := g.tail(); return l, ok }()); q != "連線方式？" {
			t.Fatalf("%s: %q", forged, q)
		}
		reads := g.shell.reads()
		if len(reads) != 1 || strings.Contains(g.shell.all(), forged) || !strings.Contains(reads[0], pqRoot) || !strings.Contains(reads[0], pqSID) {
			t.Fatalf("%s: %v", forged, reads)
		}
	}
}

func TestARunWithNoRecordedOrLiveSessionIsNullAndNeverRead(t *testing.T) {
	g := newPQRig(t, nil, "", reply(pqFound(pqAsk("toolu_1"))))
	g.exec(`UPDATE runs SET native_session_id = NULL WHERE id = 'rq'`)
	if _, ok, _ := g.tail(); ok || len(g.shell.reads()) != 0 {
		t.Fatal("read without a session")
	}
}

func TestARunWithoutARecordedSessionReadsTheLiveSessionFileUnderTheRoots(t *testing.T) {
	g := newPQRig(t, nil, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	g.exec(`UPDATE runs SET native_session_id = NULL WHERE id = 'rq'`)
	if q := question(func() (string, bool) { l, ok, _ := g.tail(); return l, ok }()); q != "連線方式？" {
		t.Fatal(q)
	}
	if reads := g.shell.reads(); len(reads) != 1 || !strings.Contains(reads[0], pqRoot) || !strings.Contains(reads[0], pqSID) {
		t.Fatal(reads)
	}
}

func TestALiveSessionThatIsNotAPlainSessionIDIsNullAndNeverRead(t *testing.T) {
	rec := pqRecorded()
	for _, bad := range []string{"../../etc/passwd", "*", "99b1*", "99b1f189?", "99b1 f189", "99b1\nf189", "../", "a/b"} {
		g := newPQRig(t, &rec, bad, reply(pqFound(pqAsk("toolu_1"))))
		if _, ok, _ := g.tail(); ok || len(g.shell.reads()) != 0 {
			t.Fatalf("%q read", bad)
		}
	}
}

func TestAFailingOrEmptyRemoteReadIsNullAndNotRetried(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, func() (string, error) { return "", errors.New("ssh: connection reset") })
	for range 3 {
		if log, ok, _ := g.tail(); ok || log != "" {
			t.Fatal(log, ok)
		}
	}
	if n := len(g.shell.reads()); n != 1 {
		t.Fatal(n)
	}
	missing := newPQRig(t, &rec, pqSID, reply(""))
	if _, ok, _ := missing.tail(); ok {
		t.Fatal("missing file")
	}
}

func TestAnAnsweredQuestionOnTheRemoteIsNotPending(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1")+"\n"+`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"User answered"}]}}`)))
	log, ok, _ := g.tail()
	if !ok || question(log, ok) != "" {
		t.Fatalf("%q %v", log, ok)
	}
}

func TestTheFreshRecheckReadsTheRemoteEveryTime(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	g.tail()
	for i := range 2 {
		log, ok, err := g.rem.RemotePendingTail(context.Background(), g.bot("bq"), g.run("rq"), "far", pendingquestion.TailBytes)
		if err != nil || question(log, ok) != "連線方式？" || len(g.shell.reads()) != i+2 {
			t.Fatal(err, ok, len(g.shell.reads()))
		}
	}
}

func TestAReplacedHostConnectionReadsAgainAndAStaleOneReadsNothing(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	g.tail()
	g.auth.Reconnect("far")
	if _, ok, fresh := g.tail(); !ok || !fresh || len(g.shell.reads()) != 2 {
		t.Fatal("a new host generation must not reuse the old entry", ok, fresh)
	}
	g.exec(`UPDATE projects SET host = 'local' WHERE id = 'pr'`)
	if _, ok, _ := g.tail(); ok || len(g.shell.reads()) != 2 {
		t.Fatal("a bot that moved host is not read")
	}
}

func TestTheShadowHostExecPortNeverReachesTheRemote(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	replay := portstest.NewFakeHostExecPort(portstest.NewCallLog())
	g.auth.SetExec(replay)
	deps := NewPendingTailDeps(TranscriptDeps{Clients: g.clients, Roots: g.roots, Homes: g.auth, Exec: replay, Probe: g.probe, Sink: g.sink,
		Messages: g.rec, Loss: g.rec, Queue: g.rec, Nudges: g.rec, Child: g.unported, CacheClock: cacheclock.New(noWindows{}, g.clock), Agy: g.unported})
	if log, ok, _ := pendingquestion.NewRemote(deps, appstate.NewBackground()).PendingTail(context.Background(), g.bot("bq"), g.run("rq"), "far"); ok || log != "" {
		t.Fatalf("%q %v", log, ok)
	}
	if len(g.shell.scripts) != 0 {
		t.Fatal(g.shell.scripts)
	}
}

func TestTheAdapterOnlyReadsTheBotsOwnHost(t *testing.T) {
	rec := pqRecorded()
	g := newPQRig(t, &rec, pqSID, reply(pqFound(pqAsk("toolu_1"))))
	deps := g.rem.D
	ctx := context.Background()
	if _, ok, err := deps.TailForSession(ctx, g.bot("bq"), g.run("rq"), "elsewhere", pqSID, pendingquestion.TailBytes); ok || err != nil || len(g.shell.reads()) != 0 {
		t.Fatal("read for another host", ok, err)
	}
	if q := question(func() (string, bool) {
		l, ok, _ := deps.TailForSession(ctx, g.bot("bq"), g.run("rq"), "far", pqSID, pendingquestion.TailBytes)
		return l, ok
	}()); q != "連線方式？" {
		t.Fatal(q)
	}
	far, _ := g.auth.Fence(ctx, "far")
	if !deps.IsCurrent(ctx, *far) {
		t.Fatal("the current fence")
	}
	g.auth.Reconnect("far")
	if deps.IsCurrent(ctx, *far) {
		t.Fatal("a replaced connection is not current")
	}
}
