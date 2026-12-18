package aiapi

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type Triage struct {
	Service *releasetriage.Service
	Exec    ports.HostExecPort
	Fence   func(context.Context) (ports.HostFence, error)
	Spawn   func(run func(ctx context.Context))
}

type triageJob struct {
	version     string
	retryFailed bool
	publishOnly bool
}

func (v *Review) isFile(ctx context.Context, path string) bool {
	st, err := v.Service.Files.Stat(ctx, path)
	return err == nil && st.Mode().IsRegular()
}

func (v *Review) binaryDiff(ctx context.Context, kind string, from *string, to string) *releasetriage.BinaryDiff {
	dir := versionsDir(kind)
	if dir == "" || from == nil || *from == to {
		return nil
	}
	script := v.agmFile(filepath.Join("bin", "claude_binary_diff.py"))
	if !v.isFile(ctx, script) {
		cwd, err := os.Getwd()
		if err != nil {
			return nil
		}
		script = filepath.Join(cwd, "scripts", "ops", "claude_binary_diff.py")
	}
	diff := releasetriage.BinaryDiff{Script: script, Old: filepath.Join(dir, *from), New: filepath.Join(dir, to)}
	if !v.isFile(ctx, diff.Old) || !v.isFile(ctx, diff.New) || !v.isFile(ctx, diff.Script) {
		return nil
	}
	return &diff
}

func (v *Review) startTriage(ctx context.Context, kind, to string, found changelog.Reply, auto bool) (map[string]any, error) {
	existing, err := triageledger.Get(ctx, v.Store, kind, to)
	if err != nil {
		return nil, failed(err)
	}
	if existing == nil && !slices.ContainsFunc(found.Sections, func(s changelog.Section) bool { return s.Version == to }) {
		return nil, ports.NewLcConflict("missing_analysis_input", map[string]any{"message": "changelog 缺少目標版本，不以其他版本替代"})
	}
	versions := []string{to}
	for _, section := range found.Sections {
		entries, err := releasetriage.BuildEntries(kind, section)
		if err != nil {
			return nil, failed(err)
		}
		if _, err := triageledger.InsertVersion(ctx, v.Store, kind, section.Version, entries); err != nil {
			return nil, failed(err)
		}
		if !slices.Contains(versions, section.Version) {
			versions = append(versions, section.Version)
		}
	}
	slices.SortStableFunc(versions, func(a, b string) int {
		x, _ := triageledger.ParseVersion(a)
		y, _ := triageledger.ParseVersion(b)
		return slices.Compare(x, y)
	})
	var jobs []triageJob
	duplicate := true
	for _, version := range versions {
		row, err := triageledger.Get(ctx, v.Store, kind, version)
		if err != nil {
			return nil, failed(err)
		}
		if row == nil {
			return nil, upstream("release-triage ledger row disappeared: " + kind + " " + version)
		}
		switch {
		case row.Status == triageledger.StatusPending:
			duplicate = false
			jobs = append(jobs, triageJob{version: version})
		case row.Status == triageledger.StatusFailed && !auto:
			jobs = append(jobs, triageJob{version: version, retryFailed: true})
		case row.Status == triageledger.StatusJudged && !auto:
			jobs = append(jobs, triageJob{version: version, publishOnly: true})
		}
	}
	if len(jobs) > 0 {
		diff := v.binaryDiff(ctx, kind, found.FromVersion, to)
		v.Triage.Spawn(func(ctx context.Context) { v.Triage.run(ctx, kind, to, jobs, diff) })
	}
	state, err := v.triageState(ctx, kind, to)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"kind": kind, "version": to, "from_version": found.FromVersion, "mode": "api", "duplicate": duplicate,
		"sections": len(found.Sections), "review": state,
	}, nil
}

func (t *Triage) run(ctx context.Context, kind, target string, jobs []triageJob, diff *releasetriage.BinaryDiff) {
	var report *string
	if diff != nil && slices.ContainsFunc(jobs, func(j triageJob) bool { return !j.publishOnly }) {
		report = t.binaryReport(ctx, kind, target, diff)
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		if job.publishOnly {
			if cfg, err := t.Service.Cfg(); err == nil && cfg.ReleaseTriage.Publish {
				_, _ = t.Service.PublishVersion(ctx, cfg.ReleaseTriage, kind, job.version)
			}
			continue
		}
		var attached *string
		if job.version == target {
			attached = report
		}
		if _, err := t.Service.RunAutoWithRetry(ctx, kind, []string{job.version}, attached, job.retryFailed); err != nil {
			slog.Warn("update triage failed", "kind", kind, "version", job.version, "error", err)
		}
	}
	t.Service.Emit("supervisor_changed", map[string]any{"release_triage": kind})
}

func (t *Triage) binaryReport(ctx context.Context, kind, target string, diff *releasetriage.BinaryDiff) *string {
	var fence ports.HostFence
	var err error
	if t.Fence == nil {
		err = errors.New("local host fence not wired")
	} else {
		fence, err = t.Fence(ctx)
	}
	if err != nil {
		slog.Warn("update triage binary diff unavailable", "kind", kind, "target", target, "error", err)
		return releasetriage.BinaryDiffUnavailable(err.Error())
	}
	return diff.Run(ctx, t.Exec, fence)
}
