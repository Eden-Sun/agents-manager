package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LocalHost  = "local"
	GitTimeout = 15 * time.Second

	PathFix = "export PATH=\"/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH\"\n" +
		"export NO_COLOR=1\nunset CLICOLOR_FORCE FORCE_COLOR CLICOLOR 2>/dev/null\n"

	sqlLiveProjects = "SELECT id, host, path, label FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"
)

type Info struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	URL   string `json:"url"`
}

func (i Info) Slug() string { return i.Owner + "/" + i.Repo }

func validOwner(owner string) bool {
	if owner == "" || len(owner) > 39 || strings.HasPrefix(owner, "-") || strings.HasSuffix(owner, "-") || strings.Contains(owner, "--") {
		return false
	}
	for _, c := range owner {
		if !isASCIIAlnum(c) && c != '-' {
			return false
		}
	}
	return true
}

func validRepoName(repo string) bool {
	if repo == "" || len(repo) > 100 || strings.HasPrefix(repo, "-") || repo == "." || repo == ".." {
		return false
	}
	for _, c := range repo {
		if !isASCIIAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c rune) bool {
	return c < 0x80 && (c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}

func cutPrefix(s string, prefixes ...string) (string, bool) {
	for _, p := range prefixes {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return rest, true
		}
	}
	return s, false
}

func ParseRemote(url string) (Info, bool) {
	u := strings.TrimSpace(url)
	var rest string
	if r, ok := strings.CutPrefix(u, "git@github.com:"); ok {
		rest = r
	} else {
		noScheme, hadScheme := cutPrefix(u, "https://", "http://", "ssh://", "git://")
		noUser := noScheme
		if i := strings.LastIndexByte(noScheme, '@'); i >= 0 {
			noUser = noScheme[i+1:]
		}
		hostPath, ok := strings.CutPrefix(noUser, "github.com")
		if !ok {
			return Info{}, false
		}
		if hadScheme {
			afterPort := hostPath
			if p, ok := strings.CutPrefix(hostPath, ":"); ok {
				afterPort = strings.TrimLeft(p, "0123456789")
			}
			if rest, ok = strings.CutPrefix(afterPort, "/"); !ok {
				return Info{}, false
			}
		} else if rest, ok = cutPrefix(hostPath, "/", ":"); !ok {
			return Info{}, false
		}
	}
	parts := strings.Split(strings.TrimRight(rest, "/"), "/")
	if len(parts) != 2 {
		return Info{}, false
	}
	owner := strings.TrimSpace(parts[0])
	repo := strings.TrimSpace(trimSuffixRepeated(strings.TrimSpace(parts[1]), ".git"))
	if !validOwner(owner) || !validRepoName(repo) {
		return Info{}, false
	}
	return Info{Owner: owner, Repo: repo, URL: fmt.Sprintf("https://github.com/%s/%s", owner, repo)}, true
}

func trimSuffixRepeated(s, suffix string) string {
	for strings.HasSuffix(s, suffix) {
		s = strings.TrimSuffix(s, suffix)
	}
	return s
}

func originScript(path string) string {
	return PathFix + "git -C " + hosts.SHQuote(path) + " remote get-url origin 2>/dev/null"
}

func infoFromOrigin(out string) *Info {
	line, _, _ := strings.Cut(out, "\n")
	line = strings.TrimSuffix(line, "\r")
	if info, ok := ParseRemote(line); ok {
		return &info
	}
	return nil
}

type Cache struct {
	mu sync.Mutex
	m  map[string]*Info
}

func NewCache() *Cache { return &Cache{m: map[string]*Info{}} }

func (c *Cache) Lookup(projectID string) (info *Info, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, known = c.m[projectID]
	return info, known
}

func (c *Cache) Cached(projectID string) *Info {
	info, _ := c.Lookup(projectID)
	return info
}

func (c *Cache) JSON(projectID string) any {
	if info := c.Cached(projectID); info != nil {
		return map[string]any{"owner": info.Owner, "repo": info.Repo, "url": info.URL}
	}
	return nil
}

func sameInfo(a, b *Info) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (c *Cache) publish(id string, info *Info) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	before, known := c.m[id]
	c.m[id] = info
	return !known || !sameInfo(before, info)
}

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Deps struct {
	Store      *db.CoreStore
	Exec       ports.HostExecPort
	Auth       ports.HostAuthority
	RemotePath func(ctx context.Context, host string) string
	Events     Emitter
	Cache      *Cache
	Issues     *IssuesCache
	Submodules *SubmodulesCache
	Clock      ports.Clock
}

type Detector struct {
	d Deps
}

func NewDetector(d Deps) *Detector { return &Detector{d: d} }

type project struct{ id, host, path, label string }

func (g *Detector) liveProjects(ctx context.Context, host string) []project {
	var out []project
	_ = g.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveProjects)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p project
			if err := rows.Scan(&p.id, &p.host, &p.path, &p.label); err != nil {
				return err
			}
			if p.host == host {
				out = append(out, p)
			}
		}
		return rows.Err()
	})
	return out
}

func (g *Detector) run(ctx context.Context, fence ports.HostFence, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, GitTimeout)
	defer cancel()
	res, err := g.d.Exec.Exec(ctx, fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		return "", fmt.Errorf("%s", msg)
	}
	return res.Stdout, nil
}

func (g *Detector) current(ctx context.Context, fence ports.HostFence) bool {
	ok, err := g.d.Auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

type probe struct {
	stale bool
	info  *Info
}

func (g *Detector) probeFenced(ctx context.Context, fence ports.HostFence, path string) probe {
	if !g.current(ctx, fence) {
		return probe{stale: true}
	}
	script := originScript(path)
	if g.d.RemotePath != nil {
		script = hosts.RemotePathPrefix(g.d.RemotePath(ctx, fence.HostID)) + script
	}
	out, err := g.run(ctx, fence, script)
	if err != nil {
		if !g.current(ctx, fence) {
			return probe{stale: true}
		}
		slog.Debug("git remote lookup failed", "host", fence.HostID, "error", err)
		return probe{}
	}
	if !g.current(ctx, fence) {
		return probe{stale: true}
	}
	return probe{info: infoFromOrigin(out)}
}

type row struct {
	id   string
	info *Info
}

func (g *Detector) commitFenced(ctx context.Context, fence ports.HostFence, rows []row) (changed, ok bool) {
	if !g.current(ctx, fence) {
		return false, false
	}
	if claimed, err := g.d.Auth.ClaimPublish(ctx, fence); err != nil || !claimed || !g.current(ctx, fence) {
		return false, false
	}
	for _, r := range rows {
		if g.d.Cache.publish(r.id, r.info) {
			changed = true
		}
	}
	return changed, true
}

func (g *Detector) detectLocal(ctx context.Context, p project) *Info {
	fence, err := g.d.Auth.Fence(ctx, LocalHost)
	if err != nil || fence == nil {
		slog.Debug("git remote lookup failed", "project", p.label, "host", p.host, "error", err)
		return nil
	}
	out, err := g.run(ctx, *fence, originScript(p.path))
	if err != nil {
		slog.Debug("git remote lookup failed", "project", p.label, "host", p.host, "error", err)
		return nil
	}
	info := infoFromOrigin(out)
	g.d.Cache.publish(p.id, info)
	return info
}

func (g *Detector) DetectProject(ctx context.Context, p db.Project) *Info {
	if p.Host == LocalHost {
		return g.detectLocal(ctx, project{id: p.ID, host: p.Host, path: p.Path, label: p.Label})
	}
	fence, err := g.d.Auth.Fence(ctx, p.Host)
	if err != nil || fence == nil {
		return nil
	}
	pr := g.probeFenced(ctx, *fence, p.Path)
	if pr.stale {
		return nil
	}
	if _, ok := g.commitFenced(ctx, *fence, []row{{p.ID, pr.info}}); !ok {
		return nil
	}
	return pr.info
}

func (g *Detector) ForgetHost(ctx context.Context, host string) {
	projects := g.liveProjects(ctx, host)
	g.d.Cache.mu.Lock()
	defer g.d.Cache.mu.Unlock()
	for _, p := range projects {
		delete(g.d.Cache.m, p.id)
	}
}

func (g *Detector) DetectHostOnce(ctx context.Context, host string) {
	projects := g.liveProjects(ctx, host)
	if host == LocalHost {
		changed := false
		for _, p := range projects {
			before, known := g.d.Cache.Lookup(p.id)
			after := g.detectLocal(ctx, p)
			if !known || !sameInfo(before, after) {
				changed = true
			}
		}
		if changed {
			g.emitChanged(ctx)
		}
		return
	}
	fence, err := g.d.Auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	rows := make([]row, 0, len(projects))
	for _, p := range projects {
		pr := g.probeFenced(ctx, *fence, p.path)
		if pr.stale {
			return
		}
		rows = append(rows, row{p.id, pr.info})
	}
	if changed, ok := g.commitFenced(ctx, *fence, rows); ok && changed {
		g.emitChanged(ctx)
	}
}

func (g *Detector) emitChanged(ctx context.Context) {
	if err := g.d.Events.Emit(ctx, eventbus.KindProjectChanged, map[string]any{}); err != nil {
		slog.Warn("could not emit project_changed", "error", err)
	}
}

type Registry struct {
	mu       sync.Mutex
	inFlight map[string]bool
}

func NewRegistry() *Registry { return &Registry{inFlight: map[string]bool{}} }

type Claim struct {
	r    *Registry
	key  string
	open bool
}

func (r *Registry) Claim(host string) *Claim {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, busy := r.inFlight[host]; busy {
		r.inFlight[host] = true
		return nil
	}
	r.inFlight[host] = false
	return &Claim{r: r, key: host, open: true}
}

func (c *Claim) Finish() bool {
	if !c.open {
		return false
	}
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	if c.r.inFlight[c.key] {
		c.r.inFlight[c.key] = false
		return true
	}
	delete(c.r.inFlight, c.key)
	c.open = false
	return false
}

func (c *Claim) Release() {
	if !c.open {
		return
	}
	c.r.mu.Lock()
	delete(c.r.inFlight, c.key)
	c.r.mu.Unlock()
	c.open = false
}

type Spawner interface {
	SpawnNamed(name string, run func(ctx context.Context))
}

type HostScan struct {
	Detector *Detector
	Registry *Registry
	Spawn    Spawner
}

func (s HostScan) DetectHost(ctx context.Context, host string) {
	claim := s.Registry.Claim(host)
	if claim == nil {
		return
	}
	if ctx.Err() != nil {
		claim.Release()
		return
	}
	s.Spawn.SpawnNamed("github host detect", func(ctx context.Context) {
		defer claim.Release()
		for {
			s.Detector.DetectHostOnce(ctx, host)
			if !claim.Finish() {
				return
			}
		}
	})
}

func (s HostScan) DetectAll(ctx context.Context) {
	s.DetectHost(ctx, LocalHost)
}
