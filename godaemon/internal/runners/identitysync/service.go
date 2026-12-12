package identitysync

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/idalias"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const syncTimeout = 30 * time.Second

var ErrMissingDeps = errors.New("identitysync: every dependency is required")

//go:embed files.py
var filesBody string

//go:embed probe.py
var probeBody string

var probe = "LC_ALL=C python3 -B -I -c " + hosts.SHQuote(idalias.Python+"\n"+filesBody+"\n"+probeBody) + " 2>/dev/null"

//go:embed helper.py
var helperBody string

var helper = idalias.Python + "\n" + filesBody + "\n" + helperBody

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
	file, err := localfs.OpenRegularFile(filepath.Join(home, rc))
	if err != nil {
		return nil
	}
	defer file.Close()
	text, err := io.ReadAll(file)
	if err != nil {
		return nil
	}
	var b strings.Builder
	for _, line := range strings.Split(string(text), "\n") {
		if t := idalias.Trim(line); strings.HasPrefix(t, "alias ") || strings.HasPrefix(t, "alias\t") {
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
	blocked := map[string]bool{}
	snapshot, _ := s.d.Tools.Snapshot(tools.LocalHost)
	localAliases := s.localRCAliases(home)
	for _, name := range snapshot.UnsyncableAliases {
		blocked[name] = true
	}
	for _, a := range localAliases {
		if a.blocked != "" {
			blocked[a.cfg.Name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(blocked)) {
		if kind, _, ok := idalias.Spec(name); ok {
			seen[name] = true
			out = append(out, candidate{name: name, kind: kind, source: tools.SourceShell, env: map[string]string{}, blocked: idalias.Blocked})
		}
	}
	for _, a := range localAliases {
		if seen[a.cfg.Name] || configured(a.cfg.Name) {
			continue
		}
		seen[a.cfg.Name] = true
		out = append(out, candidate{name: a.cfg.Name, kind: a.cfg.Kind, source: tools.SourceShell, env: a.cfg.Env, rawAlias: a.line})
	}
	for _, i := range snapshot.ShellIdentities {
		if _, ok := syncableSpec(i.Name); !ok || seen[i.Name] || configured(i.Name) {
			continue
		}
		if idalias.ValidConfig(i.Kind, i.Env, i.Args) {
			out = append(out, candidate{name: i.Name, kind: i.Kind, source: tools.SourceShell, env: normalizeEnv(i.Env, home)})
		} else {
			out = append(out, candidate{name: i.Name, kind: i.Kind, source: tools.SourceShell, env: map[string]string{}, blocked: idalias.Blocked})
		}
	}
	for _, i := range identities {
		if i.Host != tools.LocalHost || blocked[i.Name] {
			continue
		}
		c := candidate{name: i.Name, kind: i.Kind, source: tools.SourceConfig, env: map[string]string{}}
		if idalias.ValidConfig(i.Kind, i.Env, i.Args) {
			c.env, c.args = normalizeEnv(i.Env, home), i.Args
		} else {
			c.blocked = idalias.Blocked
		}
		out = append(out, c)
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
	res, err := s.d.Exec.Exec(ports.WithExecOutputLimit(ports.WithExecBudget(ctx, syncTimeout), 1<<20), fence, script, stdin)
	if res.ExitCode != 0 {
		return "", upstream(fmt.Sprintf("identity sync command failed (exit status: %d)", res.ExitCode))
	}
	if err != nil || res.StdoutTruncated || res.StderrTruncated {
		return "", upstream("identity sync command failed")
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
		return remoteState{}, err
	}
	st := remoteState{home: probeField(out, "AM_SYNC home ", ""), shell: probeField(out, "AM_SYNC shell ", "bash"), aliases: map[string]aliasIdentity{}}
	if !strings.HasPrefix(st.home, "/") || !idalias.ValidPath(st.home) || !strings.HasSuffix(idalias.Trim(out), "\nAM_SYNC end") || (st.shell != "bash" && st.shell != "zsh") {
		return remoteState{}, upstream("identity sync probe failed")
	}
	for _, a := range parseSyncAliases(out, st.home) {
		st.aliases[a.cfg.Name] = a
	}
	cached, _ := s.d.Tools.Snapshot(fence.HostID)
	for _, name := range cached.UnsyncableAliases {
		st.aliases[name] = aliasIdentity{blocked: idalias.Blocked}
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
		return nil, upstream("identity sync configuration unavailable")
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
		return different(idalias.Note, nil)
	}
	if remote, ok := st.aliases[c.name]; ok && remote.blocked != "" {
		return different(idalias.Note, nil)
	}
	same, configured := configuredOn(identities, host, c.name)
	if configured && !idalias.ValidConfig(same.Kind, same.Env, same.Args) {
		return different(idalias.Note, nil)
	}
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
		if _, exists := st.aliases[c.name]; exists {
			return different("遠端已有同名的 alias，不覆寫", nil)
		}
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
		env, alias := c.env, c.alias()
		if v.note == idalias.Note {
			env, alias = map[string]string{}, nil
		}
		items = append(items, map[string]any{
			"name": c.name, "kind": c.kind, "source": c.source, "status": v.status, "can_apply": v.status == "missing",
			"local_env": env, "remote_env": v.remoteEnv, "alias_line": alias, "note": v.note,
		})
	}
	return map[string]any{"host": host, "remote_shell": st.shell, "remote_rc": st.rc(), "already_synced": already, "items": items}, nil
}

type batch struct {
	local      []candidate
	results    []any
	writes     []any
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
	b.chooseRemote(names, dryRun, taken, func(candidate) bool { return false })
}

func (b *batch) chooseRemote(names []string, dryRun bool, taken, remoteBlocked func(candidate) bool) {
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
		case c.blocked != "" || remoteBlocked(c):
			b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": "skipped", "reason": "alias_contains_credentials", "message": idalias.Note, "created_dirs": []any{}})
		case taken(c):
			b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": "skipped", "reason": "already_exists", "created_dirs": []any{}})
		case dryRun:
			b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": "would_create",
				"reason": nil, "message": nil, "alias_line": c.alias(), "created_dirs": dirsOf(c.env)})
		default:
			b.writes = append(b.writes, map[string]any{"name": c.name, "alias_line": c.alias(), "dirs": dirsOf(c.env)})
		}
	}
}

func (b *batch) absorb(reply any, remoteHome string) {
	doc, _ := reply.(map[string]any)
	if path, ok := doc["backup_path"].(string); ok && strings.HasPrefix(path, remoteHome+"/.config/agents-manager/shell-alias-backups/") && idalias.ValidPath(path) {
		b.backupPath = path
	}
	rows, _ := doc["results"].([]any)
	expected := map[string]bool{}
	for _, write := range b.writes {
		expected[write.(map[string]any)["name"].(string)] = true
	}
	seen := make(map[string]int)
	for _, row := range rows {
		r, _ := row.(map[string]any)
		name, _ := r["name"].(string)
		if expected[name] {
			seen[name]++
		}
	}
	for _, row := range rows {
		r, _ := row.(map[string]any)
		name, _ := r["name"].(string)
		if !expected[name] || seen[name] != 1 {
			continue
		}
		c, _ := b.find(name)
		status, reason, message, alias := "skipped", any("already_exists"), any(nil), c.alias()
		var dirs []string
		if r["status"] == "created" && r["reason"] == nil {
			status, reason = "created", nil
			for _, v := range dirsOf(c.env) {
				if entries, ok := r["created_dirs"].([]any); ok && slices.Contains(entries, any(v)) {
					dirs = append(dirs, v)
				}
			}
		} else if r["reason"] == idalias.Blocked {
			reason, message, alias = idalias.Blocked, idalias.Note, nil
		}
		b.results = append(b.results, map[string]any{"name": name, "kind": c.kind, "source": c.source, "status": status, "reason": reason, "message": message, "alias_line": alias, "created_dirs": append([]string{}, dirs...)})
	}
	for _, name := range slices.Sorted(maps.Keys(expected)) {
		if seen[name] != 1 {
			b.results = append(b.results, map[string]any{"name": name, "status": "skipped", "reason": "invalid_helper_result", "created_dirs": []any{}})
		}
	}
}

func helperError(why string) string {
	switch why {
	case "no_home", "unknown_shell", "symlink", "not_a_file", "bad_dir", "syntax_check_unavailable", "syntax_check_failed", "rc_changed", "io_error":
		return why
	}
	return "identity_sync_helper_failed"
}

func (s *Service) writeRemote(ctx context.Context, fence ports.HostFence, b *batch, remoteHome string) error {
	req, err := serdejson.Marshal(map[string]any{"items": b.writes})
	if err != nil {
		return upstream(err.Error())
	}
	out, err := s.ssh(ctx, fence, "python3 -I -c "+hosts.SHQuote(helper)+" 2>/dev/null", req, false)
	if err != nil {
		return err
	}
	var reply any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &reply); err != nil {
		return upstream("identity sync helper output was not JSON")
	}
	if doc, ok := reply.(map[string]any); ok {
		if why, ok := doc["error"].(string); ok {
			return ports.NewLcConflict("identity_sync_failed", map[string]any{"host": fence.HostID, "reason": helperError(why)})
		}
	}
	b.absorb(reply, remoteHome)
	return nil
}

func (s *Service) addConfig(ctx context.Context, fence ports.HostFence, remoteHome string, c candidate) (string, error) {
	host := fence.HostID
	refused := errors.New("identity sync refused")
	reason := "host_changed"
	commit := func(ctx context.Context) error {
		return s.d.Projection.UpdateAndProject(ctx, func(cfg *config.Config) error {
			snapshot, _ := s.d.Tools.Snapshot(host)
			if slices.Contains(snapshot.UnsyncableAliases, c.name) {
				reason = idalias.Blocked
				return refused
			}
			if identity, exists := configuredOn(cfg.Identities, host, c.name); exists {
				reason = "already_exists"
				if !idalias.ValidConfig(identity.Kind, identity.Env, identity.Args) {
					reason = idalias.Blocked
				}
				return refused
			}
			args := append([]string{}, c.args...)
			cfg.Identities = append(cfg.Identities, config.IdentityCfg{Name: c.name, Kind: c.kind, Host: host, Env: maps.Clone(c.env), Args: args})
			reason = ""
			return nil
		})
	}
	var err error
	if guarded, ok := s.d.Hosts.(interface {
		RunIfCurrent(context.Context, ports.HostFence, func(context.Context) error) (bool, error)
	}); ok {
		_, err = guarded.RunIfCurrent(ctx, fence, commit)
	} else if entry, ok := s.d.Hosts.Resolve(host); ok && entry.Generation == fence.Generation {
		err = commit(ctx)
	}
	if errors.Is(err, refused) {
		return reason, nil
	}
	if err != nil {
		return "", ports.NewLcConflict("config.toml was not changed", map[string]any{"reason": "identity_sync_config_failed"})
	}
	if reason != "" || c.kind != "agy" {
		return reason, nil
	}
	raw, ok := tools.AgyIdentityHome(c.env)
	if !ok {
		return "", nil
	}
	dir := config.ExpandHome(raw, remoteHome)
	if dir == remoteHome {
		return "", nil
	}
	_, err = s.ssh(ctx, fence, tools.AgyShadowHomeSh(dir, remoteHome), nil, false)
	return "", err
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
	b.chooseRemote(names, dryRun, func(c candidate) bool {
		if _, ok := configuredOn(identities, host, c.name); ok {
			return true
		}
		_, ok := st.aliases[c.name]
		return ok
	}, func(c candidate) bool {
		if st.aliases[c.name].blocked != "" {
			return true
		}
		i, ok := configuredOn(identities, host, c.name)
		return ok && !idalias.ValidConfig(i.Kind, i.Env, i.Args)
	})
	ctx = context.WithoutCancel(ctx)
	if len(b.writes) > 0 {
		if err := s.writeRemote(ctx, fence, b, st.home); err != nil {
			return nil, err
		}
	}
	addedConfig := false
	for _, item := range b.results {
		row := item.(map[string]any)
		if row["status"] != "created" {
			continue
		}
		c, ok := b.find(row["name"].(string))
		if !ok {
			continue
		}
		if c.source == tools.SourceConfig {
			reason, err := s.addConfig(ctx, fence, st.home, c)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				row["status"], row["reason"] = "skipped", reason
				if reason == idalias.Blocked {
					row["message"] = idalias.Note
				}
				continue
			}
			addedConfig = true
		}
		created := tools.CreatedIdentity{Name: c.name, Kind: c.kind, Source: c.source}
		if dir, ok := c.env["CLAUDE_CONFIG_DIR"]; ok {
			created.ConfigDir = &dir
		}
		b.created = append(b.created, created)
	}
	if len(b.created) > 0 {
		s.publish(ctx, fence, b, addedConfig)
	}

	return map[string]any{"host": host, "dry_run": dryRun, "backup_path": b.backupPath, "shell": st.shell, "results": b.results}, nil
}

func (s *Service) publish(ctx context.Context, fence ports.HostFence, b *batch, addedConfig bool) {
	entry, ok := s.d.Hosts.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return
	}
	s.d.Tools.RecordCreatedIdentities(fence.HostID, db.Now(), b.created)
	for _, c := range b.created {
		s.d.ForgetModels(c.Name)
	}
	if addedConfig {
		s.d.Emit(ctx, "identities_changed", map[string]any{})
	}
	s.d.HostChanged(ctx, fence)
	s.d.SpawnDetect(fence.HostID)
}
