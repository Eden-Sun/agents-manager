package identitysync

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const syncTimeout = 30 * time.Second

var ErrMissingDeps = errors.New("identitysync: every dependency is required")

//go:embed probe.sh
var probe string

//go:embed helper.py
var helper string

type Config interface {
	Get() (config.Config, error)
}

type Projection interface {
	UpdateAndProject(ctx context.Context, f func(cfg *config.Config) error) error
}

type Hosts interface {
	Names() []string
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

var (
	_ Projection = (*projection.Service)(nil)
	_ Hosts      = (*hostauth.Manager)(nil)
)

type Deps struct {
	Config       Config
	Projection   Projection
	Hosts        Hosts
	Exec         ports.HostExecPort
	Tools        *tools.Cache
	ForgetModels func(identity string)
	Emit         func(ctx context.Context, kind string, payload map[string]any)
	HostChanged  func(ctx context.Context, fence ports.HostFence)
	SpawnDetect  func(host string)
	LocalEnv     func(key string) string
}

type Service struct {
	d     Deps
	mu    sync.Mutex
	locks map[string]chan struct{}
}

func New(d Deps) (*Service, error) {
	if d.Config == nil || d.Projection == nil || d.Hosts == nil || d.Exec == nil || d.Tools == nil || d.ForgetModels == nil ||
		d.Emit == nil || d.HostChanged == nil || d.SpawnDetect == nil {
		return nil, ErrMissingDeps
	}
	if d.LocalEnv == nil {
		d.LocalEnv = os.Getenv
	}
	return &Service{d: d, locks: map[string]chan struct{}{}}, nil
}

func (s *Service) lock(ctx context.Context, host string) (func(), error) {
	s.mu.Lock()
	ch, ok := s.locks[host]
	if !ok {
		ch = make(chan struct{}, 1)
		s.locks[host] = ch
	}
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func upstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func badRequest(extra map[string]any) *ports.LcError {
	body := map[string]any{"error": "bad_request"}
	maps.Copy(body, extra)
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

type candidate struct {
	name     string
	kind     string
	source   string
	env      map[string]string
	args     []string
	rawAlias string
	blocked  string
}

func (c candidate) alias() any {
	if c.blocked != "" || c.source != tools.SourceShell {
		return nil
	}
	if c.rawAlias != "" {
		return c.rawAlias
	}
	return aliasLine(c.name, c.env)
}

func (s *Service) localRCAliases(home string) []aliasIdentity {
	if home == "" {
		return nil
	}
	rc := ".bashrc"
	if strings.HasSuffix(s.d.LocalEnv("SHELL"), "/zsh") {
		rc = ".zshrc"
	}
	text, err := os.ReadFile(filepath.Join(home, rc))
	if err != nil || !utf8.Valid(text) {
		return nil
	}
	var b strings.Builder
	for _, line := range strings.Split(string(text), "\n") {
		if t := strings.TrimSpace(line); strings.Contains(t, "=") {
			b.WriteString("AM_ALIAS " + t + "\n")
		}
	}
	return parseSyncAliases(b.String(), home)
}

func (s *Service) localCandidates(identities []config.IdentityCfg) []candidate {
	home := s.d.LocalEnv("HOME")
	configured := func(name string) bool {
		return slices.ContainsFunc(identities, func(i config.IdentityCfg) bool { return i.Name == name && i.HostOrLocal() == tools.LocalHost })
	}
	var out []candidate
	seen := map[string]bool{}
	blockedNames := map[string]bool{}
	for _, a := range s.localRCAliases(home) {
		if a.blocked != "" {
			blockedNames[a.cfg.Name] = true
		}
		if configured(a.cfg.Name) && a.blocked == "" {
			continue
		}
		seen[a.cfg.Name] = true
		out = append(out, candidate{name: a.cfg.Name, kind: a.cfg.Kind, source: tools.SourceShell, env: normalizeEnv(a.cfg.Env, home), rawAlias: a.line, blocked: a.blocked})
	}
	shell, _ := s.d.Tools.ShellIdentities(tools.LocalHost)
	for _, i := range shell {
		if _, ok := syncableSpec(i.Name); !ok || seen[i.Name] || configured(i.Name) {
			continue
		}
		out = append(out, candidate{name: i.Name, kind: i.Kind, source: tools.SourceShell, env: normalizeEnv(i.Env, home)})
	}
	for _, i := range identities {
		if i.Host == tools.LocalHost && !blockedNames[i.Name] {
			out = append(out, candidate{name: i.Name, kind: i.Kind, source: tools.SourceConfig, env: normalizeEnv(i.Env, home), args: i.Args})
		}
	}
	return out
}

func (s *Service) knownHost(ctx context.Context, host string) (ports.HostFence, error) {
	if host == tools.LocalHost {
		return ports.HostFence{}, badRequest(map[string]any{"reason": "cannot_sync_local", "host": host})
	}
	if !slices.Contains(s.d.Hosts.Names(), host) {
		return ports.HostFence{}, ports.NewLcConflict("unknown_host", map[string]any{"host": host})
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return ports.HostFence{}, upstream(err.Error())
	}
	if fence == nil {
		return ports.HostFence{}, ports.NewLcConflict("host_offline", map[string]any{"host": host})
	}
	return *fence, nil
}

func (s *Service) ssh(ctx context.Context, fence ports.HostFence, script string, stdin []byte, withPath bool) (string, error) {
	entry, ok := s.d.Hosts.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return "", upstream("stale host fence for " + fence.HostID)
	}
	if withPath {
		script = hosts.RemotePathPrefix(entry.Cfg.RemotePath) + script
	}
	res, err := s.d.Exec.Exec(ports.WithExecOutputLimit(ports.WithExecBudget(ctx, syncTimeout), math.MaxInt64), fence, script, stdin)
	switch {
	case res.ExitCode != 0:
		why := strings.TrimSpace(res.Stderr)
		if why == "" {
			why = "no stderr"
		}
		return "", upstream(fmt.Sprintf("ssh %s failed (exit status: %d): %s", entry.Cfg.SSH, res.ExitCode, why))
	case errors.Is(err, context.DeadlineExceeded) && stdin != nil:
		return "", upstream(fmt.Sprintf("ssh to %s timed out", entry.Cfg.SSH))
	case errors.Is(err, context.DeadlineExceeded):
		return "", upstream(fmt.Sprintf("ssh to %s timed out after %ds", entry.Cfg.SSH, int64(syncTimeout.Seconds())))
	case err != nil:
		return "", upstream(fmt.Sprintf("run ssh %s: %s", entry.Cfg.SSH, err.Error()))
	}
	return res.Stdout, nil
}

type remoteState struct {
	home    string
	shell   string
	aliases map[string]aliasIdentity
}

func probeField(out, prefix, fallback string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return strings.TrimSpace(v)
		}
	}
	return fallback
}

func (s *Service) probeRemote(ctx context.Context, fence ports.HostFence) (remoteState, error) {
	out, err := s.ssh(ctx, fence, probe, nil, true)
	if err != nil {
		return remoteState{}, upstream("identity sync probe failed")
	}
	st := remoteState{home: probeField(out, "AM_SYNC home ", ""), shell: probeField(out, "AM_SYNC shell ", "bash"), aliases: map[string]aliasIdentity{}}
	if !strings.HasPrefix(st.home, "/") {
		return remoteState{}, upstream("remote HOME is not an absolute path")
	}
	for _, a := range parseSyncAliases(out, st.home) {
		st.aliases[a.cfg.Name] = a
	}
	return st, nil
}

func (st remoteState) rc() string {
	if st.shell == "zsh" {
		return "~/.zshrc"
	}
	return "~/.bashrc"
}

func (s *Service) identities() ([]config.IdentityCfg, error) {
	cfg, err := s.d.Config.Get()
	if err != nil {
		return nil, upstream(err.Error())
	}
	return cfg.Identities, nil
}

func configuredOn(identities []config.IdentityCfg, host, name string) (config.IdentityCfg, bool) {
	for _, i := range identities {
		if i.Host == host && i.Name == name {
			return i, true
		}
	}
	return config.IdentityCfg{}, false
}

type verdict struct {
	synced    bool
	status    string
	note      any
	remoteEnv any
}

func different(note string, remoteEnv any) verdict {
	return verdict{status: "different", note: note, remoteEnv: remoteEnv}
}

func compare(c candidate, st remoteState, identities []config.IdentityCfg, host string) verdict {
	if c.blocked != "" {
		return different(fmt.Sprintf("%s：別名含憑證（%s），請改用登入", c.name, c.blocked), nil)
	}
	if remote, ok := st.aliases[c.name]; ok && remote.blocked != "" {
		return different(fmt.Sprintf("%s：別名含憑證（%s），請改用登入", c.name, remote.blocked), nil)
	}
	same, configured := configuredOn(identities, host, c.name)
	if c.source == tools.SourceShell {
		if configured {
			return different("遠端已有同名的設定身份，不覆寫", nil)
		}
		remote, ok := st.aliases[c.name]
		if !ok {
			return verdict{status: "missing"}
		}
		env := normalizeEnv(remote.cfg.Env, st.home)
		if maps.Equal(env, c.env) {
			return verdict{synced: true}
		}
		return different("遠端已有同名的 alias 但目錄不同，不覆寫", env)
	}
	if !configured {
		return verdict{status: "missing"}
	}
	env := normalizeEnv(same.Env, st.home)
	if same.Kind == c.kind && maps.Equal(env, c.env) && slices.Equal(same.Args, c.args) {
		return verdict{synced: true}
	}
	return different("遠端已有同名的設定身份但內容不同，不覆寫", env)
}

func (s *Service) Plan(ctx context.Context, host string) (map[string]any, error) {
	fence, err := s.knownHost(ctx, host)
	if err != nil {
		return nil, err
	}
	st, err := s.probeRemote(ctx, fence)
	if err != nil {
		return nil, err
	}
	identities, err := s.identities()
	if err != nil {
		return nil, err
	}
	items, already := []any{}, 0
	for _, c := range s.localCandidates(identities) {
		v := compare(c, st, identities, host)
		if v.synced {
			already++
			continue
		}
		items = append(items, map[string]any{
			"name": c.name, "kind": c.kind, "source": c.source, "status": v.status, "can_apply": v.status == "missing",
			"local_env": c.env, "remote_env": v.remoteEnv, "alias_line": c.alias(), "note": v.note,
		})
	}
	return map[string]any{"host": host, "remote_shell": st.shell, "remote_rc": st.rc(), "already_synced": already, "items": items}, nil
}

type batch struct {
	local      []candidate
	results    []any
	writes     []any
	configAdds []candidate
	created    []tools.CreatedIdentity
	backupPath any
}

func (b *batch) find(name string) (candidate, bool) {
	for _, c := range b.local {
		if c.name == name {
			return c, true
		}
	}
	return candidate{}, false
}

func (b *batch) choose(names []string, dryRun bool, taken func(c candidate) bool) {
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		c, ok := b.find(name)
		switch {
		case !ok:
			b.results = append(b.results, map[string]any{"name": name, "status": "skipped", "reason": "not_found_on_local", "created_dirs": []any{}})
		case c.blocked != "":
			b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": "skipped", "reason": "alias_contains_credentials", "message": fmt.Sprintf("%s：別名含憑證（%s），請改用登入", name, c.blocked), "created_dirs": []any{}})
		case taken(c):
			b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": "skipped", "reason": "already_exists", "created_dirs": []any{}})
		case dryRun:
			b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": "would_create",
				"reason": nil, "message": nil, "alias_line": c.alias(), "created_dirs": dirsOf(c.env)})
		default:
			b.writes = append(b.writes, map[string]any{"name": c.name, "alias_line": c.alias(), "dirs": dirsOf(c.env)})
			if c.source == tools.SourceConfig {
				b.configAdds = append(b.configAdds, c)
			}
		}
	}
}

func (b *batch) absorb(reply any) {
	doc, _ := reply.(map[string]any)
	if path, ok := doc["backup_path"].(string); ok {
		b.backupPath = path
	}
	rows, _ := doc["results"].([]any)
	for _, row := range rows {
		r, _ := row.(map[string]any)
		name, _ := r["name"].(string)
		status, ok := r["status"].(string)
		if !ok {
			status = "skipped"
		}
		dirs, ok := r["created_dirs"]
		if !ok {
			dirs = []any{}
		}
		out := map[string]any{"name": name, "kind": nil, "source": nil, "status": status, "reason": r["reason"], "message": nil, "alias_line": nil, "created_dirs": dirs}
		if c, known := b.find(name); known {
			out["kind"], out["source"], out["alias_line"] = c.kind, c.source, c.alias()
			if status == "created" {
				created := tools.CreatedIdentity{Name: c.name, Kind: c.kind, Source: c.source}
				if dir, ok := c.env["CLAUDE_CONFIG_DIR"]; ok {
					created.ConfigDir = &dir
				}
				b.created = append(b.created, created)
			}
		}
		b.results = append(b.results, out)
	}
}

func (s *Service) writeRemote(ctx context.Context, fence ports.HostFence, b *batch) error {
	req, err := serdejson.Marshal(map[string]any{"items": b.writes})
	if err != nil {
		return upstream(err.Error())
	}
	out, err := s.ssh(ctx, fence, "python3 -I -c "+hosts.SHQuote(helper), req, false)
	if err != nil {
		return err
	}
	var reply any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &reply); err != nil {
		return upstream("identity sync helper output was not JSON")
	}
	if doc, ok := reply.(map[string]any); ok {
		if why, ok := doc["error"].(string); ok {
			return ports.NewLcConflict("identity_sync_failed", map[string]any{"host": fence.HostID, "reason": why})
		}
	}
	b.absorb(reply)
	return nil
}

func (s *Service) addConfig(ctx context.Context, fence ports.HostFence, remoteHome string, c candidate) error {
	host := fence.HostID
	if err := s.d.Projection.UpdateAndProject(ctx, func(cfg *config.Config) error {
		if _, ok := configuredOn(cfg.Identities, host, c.name); !ok {
			args := slices.Clone(c.args)
			if args == nil {
				args = []string{}
			}
			cfg.Identities = append(cfg.Identities, config.IdentityCfg{Name: c.name, Kind: c.kind, Host: host, Env: maps.Clone(c.env), Args: args})
		}
		return nil
	}); err != nil {
		return ports.NewLcConflict("config.toml was not changed", map[string]any{"reason": "identity_sync_config_failed", "message": err.Error()})
	}
	if c.kind != "agy" {
		return nil
	}
	raw, ok := tools.AgyIdentityHome(c.env)
	if !ok {
		return nil
	}
	dir := config.ExpandHome(raw, remoteHome)
	if dir == remoteHome {
		return nil
	}
	_, err := s.ssh(ctx, fence, tools.AgyShadowHomeSh(dir, remoteHome), nil, false)
	return err
}

func (s *Service) Apply(ctx context.Context, host string, names []string, dryRun bool) (map[string]any, error) {
	if len(names) == 0 {
		return nil, badRequest(map[string]any{"reason": "names_required"})
	}
	unlock, err := s.lock(ctx, host)
	if err != nil {
		return nil, upstream(err.Error())
	}
	defer unlock()
	fence, err := s.knownHost(ctx, host)
	if err != nil {
		return nil, err
	}
	st, err := s.probeRemote(ctx, fence)
	if err != nil {
		return nil, err
	}
	identities, err := s.identities()
	if err != nil {
		return nil, err
	}
	b := &batch{local: s.localCandidates(identities), results: []any{}}
	b.choose(names, dryRun, func(c candidate) bool {
		if _, ok := configuredOn(identities, host, c.name); ok {
			return true
		}
		remote, ok := st.aliases[c.name]
		return ok && (c.source == tools.SourceShell || remote.blocked != "")
	})
	ctx = context.WithoutCancel(ctx)
	if len(b.writes) > 0 {
		if err := s.writeRemote(ctx, fence, b); err != nil {
			return nil, err
		}
	}
	for _, c := range b.configAdds {
		if err := s.addConfig(ctx, fence, st.home, c); err != nil {
			return nil, err
		}
	}
	if len(b.created) > 0 || len(b.configAdds) > 0 {
		s.publish(ctx, fence, b)
	}
	return map[string]any{"host": host, "dry_run": dryRun, "backup_path": b.backupPath, "shell": st.shell, "results": b.results}, nil
}

func (s *Service) publish(ctx context.Context, fence ports.HostFence, b *batch) {
	s.d.Tools.RecordCreatedIdentities(fence.HostID, db.Now(), b.created)
	for _, c := range b.created {
		s.d.ForgetModels(c.Name)
	}
	if len(b.configAdds) > 0 {
		s.d.Emit(ctx, "identities_changed", map[string]any{})
	}
	s.d.HostChanged(ctx, fence)
	s.d.SpawnDetect(fence.HostID)
}
