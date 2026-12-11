package hostloops

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type fakeHosts struct {
	mu        sync.Mutex
	names     []string
	connected map[string]bool
	fenceErr  map[string]bool
}

func (h *fakeHosts) Names() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.names)
}

func (h *fakeHosts) Fence(_ context.Context, host string) (*ports.HostFence, error) {
	h.mu.Lock()
	broken := h.fenceErr[host]
	h.mu.Unlock()
	if broken {
		return nil, errors.New("fence down")
	}
	if !slices.Contains(h.Names(), host) {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (h *fakeHosts) Connected(host string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connected[host]
}

type recorder struct {
	mu  sync.Mutex
	log []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, s)
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

type fakeDetector struct {
	rec   *recorder
	mu    sync.Mutex
	err   error
	block chan struct{}
}

func (d *fakeDetector) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
}

func (d *fakeDetector) Detect(ctx context.Context, host string, _ ports.HostFence) (string, error) {
	d.rec.add("detect " + host)
	if d.block != nil {
		select {
		case <-d.block:
		case <-ctx.Done():
			d.rec.add("detect canceled " + host)
			return "", ctx.Err()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return "2026-12-10T00:00:00.000Z", d.err
}

type fakeEvents struct{ rec *recorder }

func (e fakeEvents) IsSharedHost(context.Context, string) bool { return false }
func (e fakeEvents) HostChanged(_ context.Context, f ports.HostFence) {
	e.rec.add("changed " + f.HostID)
}
func (e fakeEvents) BaselineDetected(_ context.Context, host string, _ ports.HostFence, at string) {
	e.rec.add("baseline " + host + " " + at)
}
func (e fakeEvents) ForgetHostObservations(_ context.Context, host string) {
	e.rec.add("forget " + host)
}
func (e fakeEvents) HostRemoved(_ context.Context, host string) { e.rec.add("removed " + host) }

type fakeAliases struct {
	cached map[string][]tools.Identity
	now    map[string][]tools.Identity
	rec    *recorder
}

func (a fakeAliases) Cached(host string) ([]tools.Identity, bool) {
	v, ok := a.cached[host]
	return v, ok
}

func (a fakeAliases) Poll(_ context.Context, host string, _ ports.HostFence) ([]tools.Identity, bool) {
	a.rec.add("poll " + host)
	v, ok := a.now[host]
	return v, ok
}

type fakeVersions struct {
	rec     *recorder
	hang    map[string]bool
	stuck   chan struct{}
	release chan struct{}
}

func (v fakeVersions) ProbeCLI(ctx context.Context, host string, _ ports.HostFence) *string {
	if v.hang[host] {
		<-ctx.Done()
		return nil
	}
	if v.release != nil {
		v.stuck <- struct{}{}
		<-v.release
	}
	cli := "herdr 0.9.2"
	return &cli
}

func (v fakeVersions) Refresh(ctx context.Context, host string, _ ports.HostFence, cli *string) bool {
	v.rec.add("refresh " + host + " " + *cli)
	return true
}

type fakeExec struct {
	mu   sync.Mutex
	out  func(host string) (ports.ExecResult, error)
	runs []string
	cmds []string
}

func (*fakeExec) PortMode() ports.Mode { return ports.ModeLive }
func (e *fakeExec) Exec(_ context.Context, f ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	e.mu.Lock()
	e.runs = append(e.runs, f.HostID)
	e.cmds = append(e.cmds, cmd)
	out := e.out
	e.mu.Unlock()
	if out == nil {
		return ports.ExecResult{}, errors.New("no fake")
	}
	return out(f.HostID)
}
func (*fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("unused")
}
func (*fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("unused")
}

type env struct {
	rec   *recorder
	hosts *fakeHosts
	det   *fakeDetector
	al    fakeAliases
	exec  *fakeExec
	set   *Set
	hooks *Hooks
}

func newEnv(names ...string) *env {
	rec := &recorder{}
	e := &env{rec: rec, hosts: &fakeHosts{names: names, connected: map[string]bool{}, fenceErr: map[string]bool{}}, det: &fakeDetector{rec: rec},
		al: fakeAliases{cached: map[string][]tools.Identity{}, now: map[string][]tools.Identity{}, rec: rec}, exec: &fakeExec{}}
	e.hooks, _ = NewHooks(fakeEvents{rec}, &fakeAfter{rec: rec})
	e.set, _ = New(Deps{Hosts: e.hosts, Detector: e.det, DetectHooks: e.hooks, Aliases: e.al, Versions: fakeVersions{rec: rec, hang: map[string]bool{}},
		Exec: e.exec, VersionBudget: 200 * time.Millisecond, AliasEvery: time.Hour, BaselineEvery: time.Hour, VersionEvery: time.Hour, PermsEvery: time.Hour})
	e.hooks.Attach(e.set)
	return e
}

func (e *env) start(name string) func() {
	for _, l := range e.set.Loops() {
		if l.Name == name {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				l.Run(ctx)
				close(done)
			}()
			return func() {
				cancel()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					panic("loop " + name + " did not stop within 2s")
				}
			}
		}
	}
	panic("no loop " + name)
}

type fakeAfter struct {
	rec     *recorder
	failRec bool
	startup chan struct{}
	set     *Set
}

func (a *fakeAfter) Reconcile(context.Context, string) error {
	a.rec.add("reconcile")
	if a.failRec {
		return errors.New("reconcile down")
	}
	return nil
}
func (a *fakeAfter) RearmRelay(context.Context, string) { a.rec.add("rearm") }
func (a *fakeAfter) queued(step string) {
	if a.set == nil {
		a.rec.add(step)
		return
	}
	peek := func(q *jobQueue) string {
		q.mu.Lock()
		defer q.mu.Unlock()
		return strings.Join(q.queue, ",")
	}
	a.rec.add(step + " detect=" + peek(a.set.detects) + " tighten=" + peek(a.set.tightens))
}
func (a *fakeAfter) BeforeDetect(context.Context, string)  { a.queued("before-detect") }
func (a *fakeAfter) BeforeTighten(context.Context, string) { a.queued("before-tighten") }
func (a *fakeAfter) AfterTighten(context.Context, string)  { a.queued("after-tighten") }
func (a *fakeAfter) WaitStartupReady(context.Context) error {
	a.rec.add("startup")
	if a.startup != nil {
		<-a.startup
	}
	return nil
}
func (a *fakeAfter) Autostart(_ context.Context, host string, reconciled bool) {
	if reconciled {
		a.rec.add("autostart " + host + " reconciled")
	} else {
		a.rec.add("autostart " + host + " unreconciled")
	}
}
