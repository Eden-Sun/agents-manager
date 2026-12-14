package hostbaseline

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

var (
	ErrHostNotFound = errors.New("host_not_found")
	ErrSuperseded   = errors.New("host_superseded")
)

type Authority interface {
	ports.HostAuthority
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type ConfigStore interface {
	Get() (config.Config, error)
}

type Deps struct {
	Auth   Authority
	Exec   ports.HostExecPort
	Tools  *tools.Cache
	Store  ConfigStore
	Cache  *baseline.Cache
	Auto   *Auto
	Tasks  ports.BgTasks
	NowRFC func() string

	ToolsInstalled func(host string)
	Disabled       func(ctx context.Context, host, kind string) bool

	SpawnDetect     func(host string)
	HostChanged     func(ctx context.Context, fence ports.HostFence)
	EmitHostChanged func(ctx context.Context, fence ports.HostFence)
	PushOpsAlert    func(ctx context.Context, key string, payload map[string]any) (bool, error)

	MuseLoginRefresh func(ctx context.Context, host string)

	ToolsJSON      func(host string, t map[string]tools.ToolInfo) any
	IdentitiesJSON func(host string, ids map[string]tools.IdentityInfo) any
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	for _, c := range []struct {
		name    string
		missing bool
	}{
		{"Auth", d.Auth == nil},
		{"Exec", d.Exec == nil},
		{"Tools", d.Tools == nil},
		{"Store", d.Store == nil},
		{"Cache", d.Cache == nil},
		{"Auto", d.Auto == nil},
		{"Tasks", d.Tasks == nil},
		{"NowRFC", d.NowRFC == nil},
		{"ToolsInstalled", d.ToolsInstalled == nil},
		{"SpawnDetect", d.SpawnDetect == nil},
		{"HostChanged", d.HostChanged == nil},
		{"EmitHostChanged", d.EmitHostChanged == nil},
		{"PushOpsAlert", d.PushOpsAlert == nil},
		{"ToolsJSON", d.ToolsJSON == nil},
		{"IdentitiesJSON", d.IdentitiesJSON == nil},
	} {
		if c.missing {
			return nil, errors.New("hostbaseline: " + c.name + " is required")
		}
	}
	return &Service{d: d}, nil
}

func (s *Service) identities(context.Context) []tools.Identity {
	cfg, err := s.d.Store.Get()
	if err != nil {
		slog.Warn("config unreadable; detecting without configured identities", "error", err)
		return nil
	}
	return cfg.Identities
}

func (s *Service) fence(ctx context.Context, host string) (ports.HostFence, error) {
	f, err := s.d.Auth.Fence(ctx, host)
	if err != nil {
		return ports.HostFence{}, err
	}
	if f == nil {
		return ports.HostFence{}, ErrHostNotFound
	}
	return *f, nil
}

func (s *Service) current(ctx context.Context, fence ports.HostFence) bool {
	ok, err := s.d.Auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

func (s *Service) detect(ctx context.Context, host string, fence ports.HostFence) (tools.HostTools, string, error) {
	probe := &probeExec{HostExecPort: s.d.Exec, s: s}
	got, err := tools.Detect(ctx, tools.Deps{Exec: probe, Auth: s.d.Auth, Config: s.identities, Disabled: s.d.Disabled, Cache: s.d.Tools, Now: s.d.NowRFC}, host, fence)
	if err != nil {
		if probe.probeErr == nil {
			return tools.HostTools{}, "", err
		}
		if !s.current(ctx, fence) {
			if ctx.Err() == nil && errors.Is(err, &ports.PortError{Kind: ports.PortConflict}) {
				return tools.HostTools{}, "", tools.SupersededError{Host: host}
			}
			return tools.HostTools{}, "", err
		}
		s.d.Cache.NoteFailure(host, err, s.d.NowRFC())
		s.d.HostChanged(ctx, fence)
		return tools.HostTools{}, "", err
	}
	s.d.ToolsInstalled(host)
	report := baseline.Report{CheckedAt: s.d.NowRFC()}
	if os, ok := baseline.OSOf(got.ProbeOut); ok {
		report.OS = &os
	}
	report.Issues, report.IssuesKnown = baseline.EvaluateShipped(got.ProbeOut)
	if host != hosts.LocalHost {
		report.Issues = slices.DeleteFunc(report.Issues, func(i baseline.Issue) bool { return i.ID == "agy.rtk_rewrite" })
	}
	s.d.Cache.Put(host, report)
	s.notify(ctx, host, report)
	return got.Tools, report.CheckedAt, nil
}

func (s *Service) notify(ctx context.Context, host string, report baseline.Report) {
	key, payload, ok := baseline.AlertFor(host, report)
	if !ok {
		return
	}
	pushed, err := s.d.PushOpsAlert(ctx, key, payload)
	if err != nil {
		slog.Error("host baseline differs; ops_alert could not be queued", "host", host, "error", err)
	} else if pushed {
		slog.Warn("host baseline differs; ops_alert queued", "host", host, "issues", len(report.Issues))
	}
}

func (s *Service) Detect(ctx context.Context, host string, fence ports.HostFence) (string, error) {
	_, checkedAt, err := s.detect(ctx, host, fence)
	return checkedAt, err
}

func (s *Service) DetectTools(ctx context.Context, host string, fence ports.HostFence) (tools.HostTools, error) {
	ht, _, err := s.detect(ctx, host, fence)
	return ht, err
}

func (s *Service) View(host string) (any, bool) {
	return s.d.Cache.View(host, time.Now())
}

func (s *Service) RefreshTools(ctx context.Context, host string) (map[string]any, error) {
	fence, err := s.fence(ctx, host)
	if err != nil {
		return nil, err
	}
	ht, _, err := s.detect(ctx, host, fence)
	if err != nil {
		if errors.Is(err, tools.ErrSuperseded) {
			return nil, superseded(host)
		}
		return nil, err
	}
	s.d.EmitHostChanged(ctx, fence)
	if s.d.MuseLoginRefresh != nil {
		if t, ok := ht.Tools["muse"]; ok && t.LoggedIn != nil && *t.LoggedIn {
			s.d.MuseLoginRefresh(ctx, host)
		}
	}
	var view any
	if v, ok := s.View(host); ok {
		view = v
	}
	return map[string]any{
		"name":             host,
		"tools":            s.d.ToolsJSON(host, ht.Tools),
		"identities":       s.d.IdentitiesJSON(host, ht.Identities),
		"shell_identities": shellIdentitiesJSON(ht.ShellIdentities),
		"tools_checked_at": ht.CheckedAt,
		"baseline":         view,
	}, nil
}

func shellIdentitiesJSON(ids []tools.Identity) []map[string]any {
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		m := map[string]any{"name": id.Name, "kind": id.Kind, "env": id.Env, "args": id.Args}
		if id.Env == nil {
			m["env"] = map[string]string{}
		}
		if id.Args == nil {
			m["args"] = []string{}
		}
		if id.Host != "" {
			m["host"] = id.Host
		}
		out = append(out, m)
	}
	return out
}

func (s *Service) ListBackups(ctx context.Context, host, script string) (string, error) {
	fence, err := s.fence(ctx, host)
	if err != nil {
		return "", err
	}
	return s.runIfCurrent(ctx, fence, script, WriteTimeout)
}

func superseded(host string) error {
	return ports.NewLcConflict("host_superseded", map[string]any{"host": host, "retryable": true})
}

func syncBusy(host string) error {
	return ports.NewLcConflict("sync_busy", map[string]any{"host": host, "retryable": true})
}

func badValue(body map[string]any) error {
	body["error"] = "bad_request"
	return &ports.LcError{Kind: ports.LcBadValue, Body: body}
}

func (s *Service) cachedPlan(host string) (baseline.Report, Plan, error) {
	cached, ok := s.d.Cache.Get(host)
	if !ok {
		return baseline.Report{}, Plan{}, ports.NewLcConflict("baseline_unknown", map[string]any{"host": host, "message": "這台主機還沒量過一致性"})
	}
	report := cached.Snapshot(time.Now())
	if !report.IssuesKnown {
		return baseline.Report{}, Plan{}, ports.NewLcConflict("baseline_unknown", map[string]any{"host": host, "message": "上一次探測沒跑完，差異未知"})
	}
	m, merr := baseline.Shipped()
	v, verr := baseline.ShippedValues()
	if merr != nil || verr != nil {
		return baseline.Report{}, Plan{}, &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "unavailable", "reason": "baseline_manifest_invalid", "host": host}}
	}
	return report, baseline.BuildOn(m, v, report.Issues, report.OS), nil
}

func (s *Service) Plan(ctx context.Context, host string) (map[string]any, error) {
	f, err := s.d.Auth.CurrentFence(ctx, host)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, ErrHostNotFound
	}
	report, plan, err := s.cachedPlan(host)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"host":       host,
		"checked_at": report.CheckedAt,
		"stale":      report.Stale,
		"plan_rev":   plan.PlanRev,
		"actions":    plan.Actions,
	}, nil
}

func (s *Service) Apply(ctx context.Context, host, planRev string, ids *[]string) (map[string]any, error) {
	fence, err := s.fence(ctx, host)
	if err != nil {
		return nil, err
	}
	cfg, err := s.d.Store.Get()
	if err != nil {
		return nil, err
	}
	switch cfg.HostBaselineMode(host) {
	case config.HostBaselineOff, config.HostBaselineInvalid:
		return nil, ports.NewLcConflict("sync_disabled", map[string]any{"host": host, "message": "這台主機沒有開一致性補齊（config.toml 的 [host_baseline.sync]）"})
	case config.HostBaselineAuto:
		return nil, ports.NewLcConflict("auto_owns_sync", map[string]any{"host": host, "message": "這台主機的一致性補齊由自動模式負責（[host_baseline.sync] 為 auto），手動補齊停用"})
	case config.HostBaselineAsk:
	}
	lock := s.d.Auto.HostLock(host)
	if !lock.TryLock() {
		return nil, syncBusy(host)
	}
	defer lock.Unlock()
	_, plan, err := s.cachedPlan(host)
	if err != nil {
		return nil, err
	}
	if plan.PlanRev != planRev {
		return nil, ports.NewLcConflict("plan_outdated", map[string]any{"host": host, "plan_rev": plan.PlanRev})
	}
	var chosen []string
	if ids != nil {
		chosen = *ids
	}
	prepared, bad, ok := baseline.Prepare(plan, chosen, ids != nil)
	if !ok {
		return nil, badValue(map[string]any{"reason": "not_fixable", "id": bad})
	}
	results := []Outcome{}
	var backupID, runErr *string
	if len(prepared.Writes) > 0 {
		id := baseline.NewBackupID()
		script, err := baseline.RenderApplySh(id, plan.PlanRev, prepared.Writes)
		if err != nil {
			return nil, err
		}
		out, err := s.runIfCurrent(context.WithoutCancel(ctx), fence, script, baseline.ScriptTimeout(prepared.Writes))
		if errors.Is(err, ErrSuperseded) {
			return nil, superseded(host)
		}
		if err != nil {
			return nil, err
		}
		run, ok := baseline.ParseApply(out, prepared.Writes)
		if !ok {
			return nil, errors.New("baseline apply output was cut short; the host may be partly written")
		}
		if run.BackupWritten {
			backupID = &id
		}
		if run.Error != "" {
			runErr = &run.Error
		}
		results = run.Outcomes
		s.d.SpawnDetect(host)
	}
	results = append(results, prepared.Manual...)
	return map[string]any{"host": host, "plan_rev": plan.PlanRev, "backup_id": backupID, "error": runErr, "results": results}, nil
}

func (s *Service) Restore(ctx context.Context, host, backupID string) (map[string]any, error) {
	if !baseline.ValidBackupID(backupID) {
		return nil, badValue(map[string]any{"reason": "invalid_backup_id"})
	}
	fence, err := s.fence(ctx, host)
	if err != nil {
		return nil, err
	}
	lock := s.d.Auto.HostLock(host)
	if !lock.TryLock() {
		return nil, syncBusy(host)
	}
	defer lock.Unlock()
	script, err := baseline.RenderRestoreSh(backupID)
	if err != nil {
		return nil, badValue(map[string]any{"reason": "invalid_backup_id"})
	}
	out, err := s.runIfCurrent(context.WithoutCancel(ctx), fence, script, WriteTimeout)
	if errors.Is(err, ErrSuperseded) {
		return nil, superseded(host)
	}
	if err != nil {
		return nil, err
	}
	run, ok := baseline.ParseRestore(out)
	if !ok {
		return nil, errors.New("baseline restore output was cut short")
	}
	switch run.Error {
	case "":
	case "not_found":
		return nil, &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "not_found", "reason": "backup_not_found"}}
	default:
		return nil, ports.NewLcConflict("restore_refused", map[string]any{"host": host, "refused": run.Error})
	}
	s.d.SpawnDetect(host)
	return map[string]any{"host": host, "backup_id": backupID, "files": run.Files}, nil
}

func (s *Service) AfterDetect(ctx context.Context, host string, fence ports.HostFence, checkedAt string) {
	lock := s.d.Auto.HostLock(host)
	if !lock.TryLock() {
		return
	}
	defer lock.Unlock()
	if !s.current(ctx, fence) {
		return
	}
	cfg, err := s.d.Store.Get()
	if err != nil {
		slog.Warn("config unreadable; host baseline auto sync skipped", "host", host, "error", err)
		return
	}
	mode := cfg.HostBaselineMode(host)
	if mode != ModeAuto {
		return
	}
	report, plan, err := s.cachedPlan(host)
	if err != nil || report.CheckedAt != checkedAt {
		return
	}
	if ok, _ := Gate(mode, plan, s.d.Auto.State(host), time.Now()); !ok {
		return
	}
	prepared, _, ok := baseline.Prepare(plan, nil, false)
	if !ok || len(prepared.Writes) == 0 {
		return
	}
	script, err := baseline.RenderApplySh(baseline.NewBackupID(), plan.PlanRev, prepared.Writes)
	if err != nil {
		return
	}
	out, err := s.runIfCurrent(context.WithoutCancel(ctx), fence, script, baseline.ScriptTimeout(prepared.Writes))
	if errors.Is(err, ErrSuperseded) {
		return
	}
	done := false
	if err == nil {
		if run, ok := baseline.ParseApply(out, prepared.Writes); ok {
			done = AllApplied(run)
		}
	}
	delay, retry := s.d.Auto.SaveResult(host, plan.PlanRev, done, time.Now())
	if done {
		s.d.SpawnDetect(host)
	} else if retry {
		s.scheduleRetry(ctx, host, delay)
	}
}

func (s *Service) scheduleRetry(ctx context.Context, host string, delay time.Duration) {
	s.d.Tasks.Go(context.WithoutCancel(ctx), "baseline auto retry", func(ctx context.Context) {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
			s.d.SpawnDetect(host)
		}
	})
}
