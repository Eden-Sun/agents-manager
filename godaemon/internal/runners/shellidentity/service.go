package shellidentity

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	hostIOTimeout = 20 * time.Second
	probeTimeout  = 8 * time.Second
	probeSentinel = "__AGM_CC_ALIAS_PROBE_OK__"
	localHost     = "local"
	kindClaude    = "claude"

	sqlLiveBotsOnHost = `SELECT b.* FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at`
	sqlRuntimeRef = `SELECT r.id FROM runs r
         JOIN bots b ON b.id=r.bot_id
         JOIN projects p ON p.id=b.project_id
         WHERE p.host=? AND p.deleted_at IS NULL AND b.deleted_at IS NULL AND b.kind='claude'
           AND r.state IN ('starting','running','stopping') AND r.runtime_identity=?
         ORDER BY r.started_at DESC LIMIT 1`
	sqlSupervisorRef = `SELECT s.id FROM supervisors s
         LEFT JOIN projects sp ON sp.id=s.project_id AND sp.deleted_at IS NULL
         LEFT JOIN bots sb ON sb.id=s.bot_id AND sb.deleted_at IS NULL
         LEFT JOIN projects bp ON bp.id=sb.project_id AND bp.deleted_at IS NULL
         WHERE s.identity=? AND ((NULLIF(trim(s.project_id),'') IS NOT NULL AND sp.host=?)
                              OR (NULLIF(trim(s.project_id),'') IS NULL AND bp.host=?))
         ORDER BY s.id LIMIT 1`
	sqlRoleRef = `SELECT sr.role FROM supervisor_roles sr
         LEFT JOIN projects sp ON sp.id=sr.project_id AND sp.deleted_at IS NULL
         LEFT JOIN bots sb ON sb.id=sr.bot_id AND sb.deleted_at IS NULL
         LEFT JOIN projects bp ON bp.id=sb.project_id AND bp.deleted_at IS NULL
         WHERE sr.identity=? AND ((NULLIF(trim(sr.project_id),'') IS NOT NULL AND sp.host=?)
                               OR (NULLIF(trim(sr.project_id),'') IS NULL AND bp.host=?))
         ORDER BY sr.role LIMIT 1`
)

//go:embed worker.py
var hostWorker string

var ErrNotReady = errors.New("shellidentity: dependencies are not wired")

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Exec interface {
	Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error)
}

type Identities interface {
	Config(ctx context.Context) []tools.Identity
	Shell(host string) ([]tools.Identity, bool)
	DropShell(ctx context.Context, fence ports.HostFence, host, kind, name string) bool
}

type IdentityFence interface {
	Exclusive(ctx context.Context, host, kind, identity string) (func(), error)
}

type Deps struct {
	Store       *db.CoreStore
	Hosts       Hosts
	Exec        Exec
	Identities  Identities
	Fence       IdentityFence
	HostChanged func(ctx context.Context, fence ports.HostFence)
	LocalShell  func() string
	Token       func() (string, error)
}

type Service struct {
	deps Deps
}

func New(deps Deps) (*Service, error) {
	if deps.Store == nil || deps.Hosts == nil || deps.Exec == nil || deps.Identities == nil || deps.Fence == nil || deps.HostChanged == nil {
		return nil, ErrNotReady
	}
	if deps.LocalShell == nil {
		deps.LocalShell = func() string { return os.Getenv("SHELL") }
	}
	if deps.Token == nil {
		deps.Token = randomToken
	}
	return &Service{deps: deps}, nil
}

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type workerReply struct {
	OK              *bool                  `json:"ok"`
	Reason          *string                `json:"reason"`
	Home            *string                `json:"home"`
	Shell           *string                `json:"shell"`
	HomeUID         *uint32                `json:"home_uid"`
	Files           map[string]*workerFile `json:"files"`
	BackupPath      *string                `json:"backup_path"`
	CandidateSHA256 *string                `json:"candidate_sha256"`
	Replaced        bool                   `json:"replaced"`
}

func (r *workerReply) ok() bool { return r != nil && r.OK != nil && *r.OK }

func (r *workerReply) reason(fallback string) string {
	if r.Reason != nil {
		return *r.Reason
	}
	return fallback
}

func (r *workerReply) snapshot(host, identity string) (*snapshot, *ports.LcError) {
	if !r.ok() {
		return nil, workerError(host, identity, r.reason("source_unknown"), r.BackupPath)
	}
	if r.Home == nil || r.Shell == nil || r.HomeUID == nil || r.Files == nil {
		return nil, plain(host, identity, "alias_source_unknown", msgUnverified)
	}
	return &snapshot{Home: *r.Home, Shell: *r.Shell, HomeUID: *r.HomeUID, Files: r.Files}, nil
}

type workerRequest struct {
	Action          string  `json:"action"`
	Profile         *string `json:"profile,omitempty"`
	ExpectedSHA256  *string `json:"expected_sha256,omitempty"`
	Candidate       *string `json:"candidate,omitempty"`
	BackupPath      *string `json:"backup_path,omitempty"`
	CandidateSHA256 *string `json:"candidate_sha256,omitempty"`
	ExpectedHome    string  `json:"expected_home"`
}

func workerCommand(local bool, home, shell string) string {
	run := "python3 -c " + hosts.SHQuote(hostWorker)
	if !local {
		return run
	}
	return "HOME=" + hosts.SHQuote(home) + " SHELL=" + hosts.SHQuote(shell) + " " + run + " 2>/dev/null"
}

func probeCommand(home, shell, name string) string {
	script := "alias " + name + "; printf '%s\\n' '" + probeSentinel + "'"
	return "HOME=" + hosts.SHQuote(home) + " SHELL=" + hosts.SHQuote(shell) + " " + hosts.SHQuote(shell) + " -lic " + hosts.SHQuote(script) + " 2>/dev/null"
}

func (s *Service) exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte, budget time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ports.WithExecBudget(ctx, budget), budget)
	defer cancel()
	res, err := s.deps.Exec.Exec(cctx, fence, cmd, stdin)
	if err != nil {
		return "", err
	}
	if fence.HostID != localHost && res.ExitCode != 0 {
		return "", errors.New("remote shell alias helper failed")
	}
	return res.Stdout, nil
}

func (s *Service) runWorker(ctx context.Context, fence ports.HostFence, home string, req workerRequest) (*workerReply, error) {
	req.ExpectedHome = home
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, err := s.exec(ctx, fence, workerCommand(fence.HostID == localHost, home, s.deps.LocalShell()), payload, hostIOTimeout)
	if err != nil {
		return nil, err
	}
	var reply workerReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		return nil, err
	}
	if reply.OK == nil {
		return nil, errors.New("shell alias helper returned invalid response")
	}
	return &reply, nil
}

func (s *Service) probe(ctx context.Context, fence ports.HostFence, home, shell, name, host string) (string, *ports.LcError) {
	output, err := s.exec(ctx, fence, probeCommand(home, shell, name), nil, probeTimeout)
	if err != nil {
		if fence.HostID == localHost {
			return "", plain(host, name, "alias_probe_failed", "The login shell could not be queried safely.")
		}
		return "", plain(host, name, "alias_probe_failed", "The host login shell could not be queried safely.")
	}
	lines := outputLines(output)
	var kept []string
	seen := false
	for _, line := range lines {
		if line == probeSentinel {
			seen = true
			continue
		}
		kept = append(kept, line)
	}
	if !seen {
		return "", plain(host, name, "alias_probe_failed", "The login shell did not complete the alias verification command.")
	}
	return strings.Join(kept, "\n"), nil
}

func (s *Service) conditionalRestore(ctx context.Context, fence ports.HostFence, home, profile, backup, candidateSHA string) bool {
	reply, err := s.runWorker(ctx, fence, home, workerRequest{Action: "restore", Profile: &profile, BackupPath: &backup, CandidateSHA256: &candidateSHA})
	return err == nil && reply.ok()
}

func scalar(ctx context.Context, c db.CoreConn, query string, args ...any) (string, bool, error) {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", false, rows.Err()
	}
	var v string
	if err := rows.Scan(db.StrictDests(&v)...); err != nil {
		return "", false, err
	}
	return v, true, rows.Err()
}

func botReference(ctx context.Context, c db.CoreConn, host, identity string) (string, bool, error) {
	rows, err := c.QueryContext(ctx, sqlLiveBotsOnHost, host)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "", false, err
	}
	at := map[string]int{"id": -1, "kind": -1, "identity": -1}
	for i, col := range cols {
		if _, wanted := at[col]; wanted {
			at[col] = i
		}
	}
	for name, i := range at {
		if i < 0 {
			return "", false, errors.New("bots." + name + " is missing")
		}
	}
	for rows.Next() {
		cells := make([]any, len(cols))
		for i := range cells {
			cells[i] = new(any)
		}
		var id, kind string
		var botIdentity *string
		strict := db.StrictDests(&id, &kind, &botIdentity)
		cells[at["id"]], cells[at["kind"]], cells[at["identity"]] = strict[0], strict[1], strict[2]
		if err := rows.Scan(cells...); err != nil {
			return "", false, err
		}
		if explicitlyReferences(kind, botIdentity, identity) {
			return id, true, nil
		}
	}
	return "", false, rows.Err()
}

func (s *Service) firstReference(ctx context.Context, host, identity string) (*Ref, error) {
	var out *Ref
	err := s.deps.Store.Read(func(c db.CoreConn) error {
		if id, ok, err := botReference(ctx, c, host, identity); err != nil || ok {
			if ok {
				out = &Ref{Type: "bot", ID: id}
			}
			return err
		}
		for _, q := range []struct {
			kind, sql string
			args      []any
		}{
			{"runtime", sqlRuntimeRef, []any{host, identity}},
			{"supervisor", sqlSupervisorRef, []any{identity, host, host}},
			{"supervisor_role", sqlRoleRef, []any{identity, host, host}},
		} {
			id, ok, err := scalar(ctx, c, q.sql, q.args...)
			if err != nil {
				return err
			}
			if ok {
				out = &Ref{Type: q.kind, ID: id}
				return nil
			}
		}
		return nil
	})
	return out, err
}

func (s *Service) Delete(ctx context.Context, host, identity string) (map[string]any, error) {
	release, err := s.deps.Fence.Exclusive(ctx, host, kindClaude, identity)
	if err != nil {
		return nil, err
	}
	defer release()
	fence, err := s.deps.Hosts.Fence(ctx, host)
	if cause := ctx.Err(); cause != nil {
		return nil, cause
	}
	if err != nil || fence == nil {
		return nil, &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{
			"error": "not_found", "reason": "host_not_found", "host": host, "kind": kindClaude, "identity": identity,
		}}
	}
	var out map[string]any
	var failure error
	current, err := s.deps.Hosts.RunIfCurrent(ctx, *fence, func(ctx context.Context) error {
		out, failure = s.deleteOnHost(ctx, *fence, host, identity)
		return nil
	})
	if !current {
		if err != nil && ctx.Err() != nil {
			return nil, err
		}
		return nil, plain(host, identity, "host_superseded", "The host connection changed before this operation began.")
	}
	return out, failure
}

func (s *Service) restoreFailure(ctx context.Context, fence ports.HostFence, host, name, home string, c *candidate, backup, candidateSHA string, refs []Ref, restoredReason, restoredMessage, conflictMessage string) error {
	restored := s.conditionalRestore(ctx, fence, home, c.Profile, backup, candidateSHA)
	if restored {
		return conflict(host, name, restoredReason, restoredMessage, &backup, refs, &restored)
	}
	return conflict(host, name, "alias_restore_conflict", conflictMessage, &backup, refs, &restored)
}

func (s *Service) deleteOnHost(ctx context.Context, fence ports.HostFence, host, name string) (map[string]any, error) {
	shell, known := s.deps.Identities.Shell(host)
	source, found := "", false
	for _, e := range tools.MergeIdentities(s.deps.Identities.Config(ctx), host, shell, known) {
		if e.Identity.Name == name && e.Identity.Kind == kindClaude {
			source, found = e.Source, true
			break
		}
	}
	if !found {
		return nil, plain(host, name, "alias_source_unknown", "The current host snapshot does not identify this shell alias.")
	}
	if source != tools.SourceShell {
		return nil, plain(host, name, "identity_source_mismatch", "A config identity with this name takes precedence; this endpoint only removes shell aliases.")
	}

	reference, err := s.firstReference(ctx, host, name)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUnavailable, Cause: err, Body: map[string]any{
			"error": "identity_reference_check_failed", "reason": "identity_reference_check_failed",
			"host": host, "kind": kindClaude, "identity": name, "retryable": true, "retry_after_secs": 10,
			"message": "Could not verify identity references; no files were changed.",
		}}
	}
	if reference != nil {
		return nil, conflict(host, name, "identity_in_use", "A Bot or supervisor role still explicitly references this identity.", nil, []Ref{*reference}, nil)
	}

	home, err := s.deps.Hosts.Home(ctx, fence)
	if err != nil {
		return nil, plain(host, name, "alias_source_unknown", "The target host home directory is unavailable.")
	}
	reply, err := s.runWorker(ctx, fence, home, workerRequest{Action: "snapshot"})
	if err != nil {
		return nil, plain(host, name, "alias_source_unknown", "The host startup files could not be inspected safely.")
	}
	snap, lcErr := reply.snapshot(host, name)
	if lcErr != nil {
		return nil, lcErr
	}
	if snap.Home != home {
		return nil, plain(host, name, "alias_source_unknown", "The host home directory changed during inspection.")
	}
	active, lcErr := s.probe(ctx, fence, home, snap.Shell, name, host)
	if lcErr != nil {
		return nil, lcErr
	}
	cand, lcErr := sourceCandidate(snap, name, active, host)
	if lcErr != nil {
		return nil, lcErr
	}
	expected := digest(cand.Original)
	seed, err := s.deps.Token()
	if err != nil {
		return nil, plain(host, name, "alias_backup_failed", "A private retained backup could not be created.")
	}
	intended := home + "/.config/agents-manager/shell-alias-backups/" + cand.Profile + "-" + digest(seed)[:32] + ".bak"
	stage := workerRequest{Profile: &cand.Profile, ExpectedSHA256: &expected, Candidate: &cand.Replacement, BackupPath: &intended}
	stage.Action = "prepare"
	prepared, err := s.runWorker(ctx, fence, home, stage)
	if err != nil {
		stage.Action = "verify_backup"
		prepared, err = s.runWorker(ctx, fence, home, stage)
		if err != nil || !prepared.ok() {
			return nil, conflict(host, name, "alias_backup_unconfirmed", "The backup could not be confirmed; the startup file was not changed. The intended backup location is provided for inspection.", &intended, nil, nil)
		}
	}
	if !prepared.ok() {
		return nil, workerError(host, name, prepared.reason("backup_failed"), prepared.BackupPath)
	}
	if prepared.BackupPath == nil {
		return nil, plain(host, name, "alias_backup_failed", "The retained backup path was not confirmed; the startup file was not changed.")
	}
	backup := *prepared.BackupPath
	candidateSHA := digest(cand.Replacement)
	if prepared.CandidateSHA256 != nil {
		candidateSHA = *prepared.CandidateSHA256
	}
	restore := func(refs []Ref, reason, restoredMessage, conflictMessage string) error {
		return s.restoreFailure(ctx, fence, host, name, home, cand, backup, candidateSHA, refs, reason, restoredMessage, conflictMessage)
	}

	committed, err := s.runWorker(ctx, fence, home, workerRequest{Action: "commit", Profile: &cand.Profile, ExpectedSHA256: &expected, Candidate: &cand.Replacement, BackupPath: &backup, CandidateSHA256: &candidateSHA})
	if err != nil {
		return nil, restore(nil, "alias_commit_outcome_unknown",
			"The commit result was not received; conditional restore completed from the retained backup.",
			"The commit result was not received; conditional restore could not safely replace the current file.")
	}
	if !committed.ok() {
		reason, message := workerReason(committed.reason("commit_failed"))
		if !committed.Replaced {
			return nil, conflict(host, name, reason, message, &backup, nil, nil)
		}
		return nil, restore(nil, reason, message, "The write failed after replacement, and conditional restore could not safely replace the current file.")
	}

	after, lcErr := s.probe(ctx, fence, home, snap.Shell, name, host)
	if lcErr != nil {
		return nil, restore(nil, "alias_probe_failed",
			"The post-write login-shell check failed; the original file was conditionally restored.",
			"The post-write login-shell check failed, and conditional restore could not safely replace the current file.")
	}
	_, still, lcErr := parseProbe(after, name, host)
	if lcErr != nil {
		return nil, restore(nil, "alias_probe_failed",
			"The post-write login-shell output could not be verified; the original file was conditionally restored.",
			"The post-write login-shell output could not be verified, and conditional restore could not safely replace the current file.")
	}
	if still {
		return nil, restore(nil, "alias_still_defined",
			"The login shell still reports this alias; the original file was conditionally restored.",
			"The login shell still reports this alias, and conditional restore could not safely replace the current file.")
	}

	reference, err = s.firstReference(ctx, host, name)
	if err != nil {
		return nil, restore(nil, "identity_reference_check_failed",
			"Identity references could not be rechecked; the original file was conditionally restored.",
			"Identity references could not be rechecked, and conditional restore could not safely replace the current file.")
	}
	if reference != nil {
		return nil, restore([]Ref{*reference}, "alias_new_reference",
			"A matching identity reference appeared during removal; the original file was conditionally restored.",
			"A matching identity reference appeared during removal, and conditional restore could not safely replace the current file.")
	}

	publish, err := s.deps.Hosts.Fence(ctx, host)
	if err != nil || publish == nil {
		return nil, conflict(host, name, "host_superseded", "The alias was removed but the host cache could not be refreshed.", &backup, nil, nil)
	}
	if !publish.SameAuthority(fence) {
		return nil, conflict(host, name, "host_superseded", "The alias was removed but the host authority changed before cache refresh.", &backup, nil, nil)
	}
	s.deps.Identities.DropShell(ctx, *publish, host, kindClaude, name)
	s.deps.HostChanged(ctx, *publish)
	return map[string]any{
		"ok": true, "host": host, "kind": kindClaude, "identity": name, "backup_path": backup,
		"warning": "external_editor_window",
	}, nil
}
