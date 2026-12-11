package quota

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

type remoteSessions struct {
	hosts []string
	err   error
}

func (s *remoteSessions) RemoteSession(_ context.Context, host string, _ ports.HostFence) (ports.SessionID, error) {
	s.hosts = append(s.hosts, host)
	return "am", s.err
}

func (s *remoteSessions) ProbeTag(context.Context, string) (string, bool) { return "", false }

type probeSockets struct {
	err   error
	blank bool
}

func (s probeSockets) ProbeSocket(_ context.Context, fence ports.HostFence, session ports.SessionID) (string, error) {
	if s.err != nil || s.blank {
		return "", s.err
	}
	return "/run/herdr/" + string(fence.HostID) + "/" + string(session) + ".sock", nil
}

func intentMethods(h *shadow.ReplayHerdr) string {
	var out []string
	for _, w := range h.Intents() {
		out = append(out, w.Method+"@"+string(w.Session))
	}
	return strings.Join(out, ",")
}

func TestUnderShadowTheAgyPaneProbeOnlyRecordsHerdrIntents(t *testing.T) {
	m, _ := markedEnv()
	h := shadow.NewReplayHerdr(nil, nil)
	sessions := &remoteSessions{}
	clients := HerdrProbeClients{Herdr: h, Sessions: sessions, Sockets: probeSockets{}}
	if clients.PortMode() != ports.ModeReplay {
		t.Fatal("probe clients carry the herdr port's mode")
	}
	p := NewAgyProbes(&agyExec{}, &agyFences{current: true}, clients, m, &nopLocks{})
	if _, pf := p.PaneProbe(context.Background(), "m", remote, "agy", nil); pf == nil {
		t.Fatal("a replayed herdr has no screen to read, so the probe fails")
	}
	got := intentMethods(h)
	if got != "workspace.create@am,pane.send_text@am,pane.send_keys@am,workspace.close@am" || len(sessions.hosts) != 1 {
		t.Fatalf("every write went to the shadow herdr as an intent, nothing ran: %s %v", got, sessions.hosts)
	}

	h = shadow.NewReplayHerdr(nil, nil)
	local := ports.HostFence{HostID: "local", Generation: 1}
	pane, err := HerdrProbeClients{Herdr: h, Sessions: sessions, Sockets: probeSockets{}}.ClientForFence(context.Background(), "local", local)
	if err != nil || pane.(HerdrProbePane).Session != ports.ProbeSession || len(sessions.hosts) != 1 {
		t.Fatal("the local probe uses the am-quota session", pane, err, sessions.hosts)
	}
	if pane.Socket() != "/run/herdr/local/am-quota.sock" {
		t.Fatal("the registry key is the session's herdr socket path, as in the Rust file", pane.Socket())
	}
	if pane, err := (HerdrProbeClients{Herdr: shadow.NewReplayHerdr(nil, nil), Sessions: sessions, Sockets: probeSockets{err: errors.New("no socket")}}).ClientForFence(context.Background(), "local", local); err == nil || pane != nil {
		t.Fatal("a session whose socket is unknown cannot own probe workspaces", pane, err)
	}
	if got := intentMethods(h); got != "probe_session.ensure@am-quota" {
		t.Fatal(got)
	}
	down := HerdrProbeClients{Herdr: shadow.NewReplayHerdr(nil, nil), Sessions: &remoteSessions{err: errors.New("host `m` is not connected")}, Sockets: probeSockets{}}
	if pane, err := down.ClientForFence(context.Background(), "m", remote); err == nil || pane != nil {
		t.Fatal("a host with no herdr session has no probe client", pane, err)
	}
}

func TestProbeClientsWithoutASocketResolverRefuseBeforeTouchingHerdr(t *testing.T) {
	for host, fence := range map[string]ports.HostFence{"local": {HostID: "local", Generation: 1}, "m": remote} {
		h := shadow.NewReplayHerdr(nil, nil)
		sessions := &remoteSessions{}
		pane, err := HerdrProbeClients{Herdr: h, Sessions: sessions}.ClientForFence(context.Background(), host, fence)
		if err == nil || pane != nil {
			t.Fatal("clients built without a resolver cannot key their probes", host, pane, err)
		}
		if got := intentMethods(h); got != "" || len(sessions.hosts) != 0 {
			t.Fatalf("%s: no probe session is ensured or borrowed first: %q %v", host, got, sessions.hosts)
		}
	}
}

func TestProbeClientsRefuseASessionWhoseResolverReturnsNoSocket(t *testing.T) {
	for host, fence := range map[string]ports.HostFence{"local": {HostID: "local", Generation: 1}, "m": remote} {
		pane, err := HerdrProbeClients{Herdr: shadow.NewReplayHerdr(nil, nil), Sessions: &remoteSessions{}, Sockets: probeSockets{blank: true}}.ClientForFence(context.Background(), host, fence)
		if err == nil || pane != nil {
			t.Fatal("a probe pane with no socket could not be keyed or cleaned up", host, pane, err)
		}
	}
}
