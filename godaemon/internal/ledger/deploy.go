package ledger

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const gitTimeout = 20 * time.Second

type LocalFence interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type ancestry struct{ sha, live string }

type Deploy struct {
	Exec    ports.HostExecPort
	Hosts   LocalFence
	FS      ports.LocalFS
	Exe     string
	Home    string
	LiveSHA func(ctx context.Context) (string, bool)

	mu       sync.Mutex
	ancestor map[ancestry]bool
	verified map[string]string
}

type DeployLookup func(ctx context.Context, item Item) *string

func (d *Deploy) Ready() bool {
	return d != nil && d.FS != nil && d.Exec != nil && d.Hosts != nil && d.LiveSHA != nil
}

func (d *Deploy) For(ctx context.Context, projectPath string) (DeployLookup, bool) {
	if d == nil {
		return nil, false
	}
	none := func(context.Context, Item) *string { return nil }
	repo := d.repoDir(ctx)
	if !sameRepo(projectPath, repo) {
		return none, true
	}
	live, ok := d.LiveSHA(ctx)
	if !ok || live == "" {
		return none, true
	}
	fence, err := d.Hosts.CurrentFence(ctx, hosts.LocalHost)
	if err != nil || fence == nil {
		return none, true
	}
	g := repoGit{d: d, fence: *fence, repo: repo}
	return func(ctx context.Context, item Item) *string { return g.state(ctx, live, item) }, true
}

func (d *Deploy) repoDir(ctx context.Context) string {
	for dir := d.Exe; ; dir = filepath.Dir(dir) {
		if _, err := d.FS.Stat(ctx, filepath.Join(dir, ".git")); err == nil {
			if st, err := d.FS.Stat(ctx, filepath.Join(dir, "daemon", "Cargo.toml")); err == nil && st.Mode().IsRegular() {
				return dir
			}
		}
		if filepath.Dir(dir) == dir {
			return filepath.Join(d.Home, "project/agents-manager")
		}
	}
}

func pathParts(p string) []string {
	var out []string
	for i, part := range strings.Split(p, "/") {
		if part == "" && i > 0 || part == "." && i > 0 {
			continue
		}
		out = append(out, part)
	}
	return out
}

func sameRepo(projectPath, repo string) bool {
	return slices.Equal(pathParts(strings.TrimRight(projectPath, "/")), pathParts(repo))
}

type repoGit struct {
	d     *Deploy
	fence ports.HostFence
	repo  string
}

func (g repoGit) run(ctx context.Context, args ...string) (ports.ExecResult, bool) {
	cmd := "exec env GIT_TERMINAL_PROMPT=0 git -C " + hosts.SHQuote(g.repo)
	for _, a := range args {
		cmd += " " + hosts.SHQuote(a)
	}
	res, err := g.d.Exec.Exec(ports.WithExecBudget(ctx, gitTimeout), g.fence, cmd, nil)
	return res, err == nil
}

func (g repoGit) verifyCommit(ctx context.Context, token string) (string, bool) {
	g.d.mu.Lock()
	hit, ok := g.d.verified[token]
	g.d.mu.Unlock()
	if ok {
		return hit, true
	}
	res, ok := g.run(ctx, "rev-parse", "--verify", "--quiet", token+"^{commit}")
	if !ok || res.ExitCode != 0 {
		return "", false
	}
	full := strings.TrimSpace(strings.ToValidUTF8(res.Stdout, "�"))
	if full == "" {
		return "", false
	}
	g.d.mu.Lock()
	defer g.d.mu.Unlock()
	if g.d.verified == nil {
		g.d.verified = map[string]string{}
	}
	g.d.verified[token] = full
	return full, true
}

func (g repoGit) isAncestor(ctx context.Context, sha, live string) (ancestor, known bool) {
	key := ancestry{sha, live}
	g.d.mu.Lock()
	hit, ok := g.d.ancestor[key]
	g.d.mu.Unlock()
	if ok {
		return hit, true
	}
	res, ok := g.run(ctx, "merge-base", "--is-ancestor", sha, live)
	if !ok || res.ExitCode != 0 && res.ExitCode != 1 {
		return false, false
	}
	g.d.mu.Lock()
	defer g.d.mu.Unlock()
	if g.d.ancestor == nil {
		g.d.ancestor = map[ancestry]bool{}
	}
	g.d.ancestor[key] = res.ExitCode == 0
	return res.ExitCode == 0, true
}

func (g repoGit) state(ctx context.Context, live string, item Item) *string {
	if item.Status != "answered" {
		return nil
	}
	var shas []string
	if item.DeploySHA != nil && *item.DeploySHA != "" {
		shas = []string{*item.DeploySHA}
	} else {
		for _, token := range DeliverableSHAs(item.Deliverable) {
			if full, ok := g.verifyCommit(ctx, token); ok {
				shas = append(shas, full)
			}
		}
	}
	if len(shas) == 0 {
		return nil
	}
	state := "live"
	for _, sha := range shas {
		ancestor, known := g.isAncestor(ctx, sha, live)
		if !known {
			return nil
		}
		if !ancestor {
			state = "pending"
		}
	}
	return &state
}
