package changelogtext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ledgerDir  = "changelog-translate"
	archiveDir = "changelog-translate-usage"

	stateReserved    = "reserved"
	stateInFlight    = "in_flight"
	stateCompleted   = "completed"
	stateFailed      = "failed"
	stateInterrupted = "interrupted"
)

var (
	errMissing = errors.New("changelog translation job is missing")
	errCorrupt = errors.New("changelog translation job is corrupt")
)

type outSection struct {
	Version string `json:"version"`
	Body    string `json:"body"`
}

type storedUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
}

type attempt struct {
	ID             string       `json:"id"`
	StartedAt      string       `json:"started_at"`
	FinishedAt     *string      `json:"finished_at"`
	State          string       `json:"state"`
	ErrorKind      *string      `json:"error_kind"`
	Error          *string      `json:"error"`
	RequestedModel string       `json:"requested_model"`
	Model          *string      `json:"model"`
	Usage          *storedUsage `json:"usage"`
	RetryAfter     *string      `json:"retry_after"`
	StopReason     *string      `json:"stop_reason"`
	Sent           bool         `json:"sent"`
}

type sourceHash struct {
	Version string `json:"version"`
	Hash    string `json:"hash"`
}

type job struct {
	Fingerprint      string       `json:"fingerprint"`
	Status           string       `json:"status"`
	Attempts         []attempt    `json:"attempts"`
	Summary          []string     `json:"summary"`
	Sections         []outSection `json:"sections"`
	Coverage         string       `json:"coverage"`
	TruncatedInput   bool         `json:"truncated_input"`
	Lang             string       `json:"lang"`
	IncludedVersions []string     `json:"included_versions"`
	OmittedVersions  []string     `json:"omitted_versions"`
	Scope            string       `json:"scope" serde:"default"`
	Source           []sourceHash `json:"source" serde:"default"`
}

func (j *job) last() *attempt {
	if len(j.Attempts) == 0 {
		return nil
	}
	return &j.Attempts[len(j.Attempts)-1]
}

func (j *job) state() string {
	if a := j.last(); a != nil {
		return a.State
	}
	return stateFailed
}

func (j *job) busy() bool { return j.state() == stateReserved || j.state() == stateInFlight }

func (j *job) settled() bool { return j.state() == stateCompleted }

func (j *job) sent() int {
	n := 0
	for _, a := range j.Attempts {
		if a.Sent {
			n++
		}
	}
	return n
}

func (j *job) attempt(id string) *attempt {
	i := slices.IndexFunc(j.Attempts, func(a attempt) bool { return a.ID == id })
	if i < 0 {
		return nil
	}
	return &j.Attempts[i]
}

func bodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func validFingerprint(fp string) bool {
	return len(fp) == 64 && strings.Trim(fp, "0123456789abcdef") == ""
}

type store struct {
	files ports.LocalFS
	dir   string
}

func (s store) hot() string { return filepath.Join(s.dir, ledgerDir) }

func (s store) archive() string { return filepath.Join(s.dir, archiveDir) }

func (s store) path(fp string) string { return filepath.Join(s.hot(), fp+".json") }

func (s store) archivePath(fp string) string { return filepath.Join(s.archive(), fp+".json") }

func (s store) save(ctx context.Context, path string, j job) error {
	dir := filepath.Dir(path)
	if err := s.files.MkdirAll(ctx, dir, 0o755); err != nil {
		return err
	}
	if err := s.files.Chmod(ctx, dir, 0o700); err != nil {
		return err
	}
	if a := j.last(); a != nil {
		j.Status = a.State
	}
	raw, err := serdejson.MarshalPretty(j)
	if err != nil {
		return err
	}
	return s.files.WriteFileAtomic(ctx, path, raw, 0o600)
}

func decodeJob(path string, raw []byte, strict bool) (job, error) {
	var j job
	if err := serdejson.UnmarshalWithOptions(raw, &j, serdejson.UnmarshalOptions{DenyUnknownFields: strict}); err != nil {
		return job{}, errCorrupt
	}
	if j.Fingerprint != strings.TrimSuffix(filepath.Base(path), ".json") || strict && !validFingerprint(j.Fingerprint) {
		return job{}, errCorrupt
	}
	if j.Source == nil {
		j.Source = []sourceHash{}
	}
	return j, nil
}

func (s store) read(ctx context.Context, path string) (job, error) {
	raw, err := s.files.ReadFile(ctx, path, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return job{}, errMissing
	case err != nil:
		return job{}, errCorrupt
	}
	return decodeJob(path, raw, false)
}

func (s store) load(ctx context.Context, fp string) (job, error) {
	j, err := s.read(ctx, s.path(fp))
	if !errors.Is(err, errMissing) {
		return j, err
	}
	old, archiveErr := s.read(ctx, s.archivePath(fp))
	switch {
	case archiveErr != nil:
		return job{}, archiveErr
	case old.settled() && len(old.Sections) > 0:
		return old, nil
	}
	return job{}, errMissing
}

func (s store) loadStrict(ctx context.Context, path string) (job, error) {
	raw, err := s.files.ReadFile(ctx, path, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return job{}, errMissing
	case err != nil:
		return job{}, errCorrupt
	}
	return decodeJob(path, raw, true)
}

func (s store) jsonPaths(ctx context.Context, dir string) []string {
	entries, _ := s.files.ReadDir(ctx, dir)
	var out []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func (s store) jobs(ctx context.Context) []job {
	var out []job
	seen := map[string]bool{}
	for _, p := range s.jsonPaths(ctx, s.hot()) {
		if j, err := s.read(ctx, p); err == nil {
			out, seen[j.Fingerprint] = append(out, j), true
		}
	}
	for _, p := range s.jsonPaths(ctx, s.archive()) {
		if j, err := s.read(ctx, p); err == nil && j.settled() && len(j.Sections) > 0 && !seen[j.Fingerprint] {
			out, seen[j.Fingerprint] = append(out, j), true
		}
	}
	return out
}

func (s store) settle(ctx context.Context, now string, startedIDs map[string]struct{}) error {
	entries, err := s.files.ReadDir(ctx, s.hot())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		p := filepath.Join(s.hot(), entry.Name())
		raw, err := s.files.ReadFile(ctx, p, 0)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		j, err := decodeJob(p, raw, false)
		if err != nil || !j.busy() {
			continue
		}
		if _, startedHere := startedIDs[j.last().ID]; startedHere {
			continue
		}
		a, why := j.last(), "restart"
		a.Sent = a.State == stateInFlight
		if !a.Sent {
			why = "not_sent"
		}
		a.State, a.Usage, a.Error, a.ErrorKind, a.FinishedAt = stateInterrupted, nil, &why, nil, &now
		if err := s.save(ctx, p, j); err != nil {
			return err
		}
	}
	return ctx.Err()
}
