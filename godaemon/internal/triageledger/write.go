package triageledger

import (
	"context"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	DispatchStaleHours = 6
	MaxAttempts        = 3
)

const (
	StatusPending    = "pending"
	StatusDispatched = "dispatched"
	StatusJudged     = "judged"
	StatusPublished  = "published"
	StatusEmpty      = "empty"
	StatusFailed     = "failed"
)

const (
	BucketKept    = "kept"
	BucketDropped = "dropped"
)

const nanoLayout = "2006-01-02T15:04:05.000000000Z"

var Kinds = []string{"claude", "codex", "agy", "grok"}

func Supported(kind string) bool {
	for _, k := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

func NowTS() string { return db.Now() }

func ParseTime(value string) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(value)
	if !ok {
		return time.Time{}, false
	}
	secs, nanos := t.Split()
	return time.Unix(secs, int64(nanos)).UTC(), true
}

func normalizeIssueCreatedAt(value string) (string, bool) {
	t, ok := ParseTime(value)
	if !ok {
		return "", false
	}
	return t.Format(nanoLayout), true
}

func readRows(ctx context.Context, s *db.CoreStore, query string, args ...any) ([]Row, error) {
	var raws []rawRow
	err := s.Read(func(q db.CoreConn) error {
		var err error
		raws, err = queryRaw(ctx, q, query, args...)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(raws))
	for _, raw := range raws {
		r, err := decodeRaw(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func Get(ctx context.Context, s *db.CoreStore, kind, version string) (*Row, error) {
	rows, err := readRows(ctx, s, "SELECT "+columns+" FROM release_triage WHERE kind = ? AND version = ?", kind, version)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func Rows(ctx context.Context, s *db.CoreStore, kind, version *string) ([]Row, error) {
	out, err := readRows(ctx, s, listSQL, nullable(kind), nullable(version))
	if err != nil {
		return nil, err
	}
	sortRows(out)
	return out, nil
}

func RowsWithStatus(ctx context.Context, s *db.CoreStore, kind, status string) ([]Row, error) {
	rows, err := Rows(ctx, s, &kind, nil)
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, r := range rows {
		if r.Status == status {
			out = append(out, r)
		}
	}
	return out, nil
}

func MaxVersion(ctx context.Context, s *db.CoreStore, kind string) (*string, error) {
	var versions []string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT version FROM release_triage WHERE kind = ?", kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			versions = append(versions, v)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	var best *string
	var bestParts []uint64
	for _, v := range versions {
		parts, ok := ParseVersion(v)
		if !ok {
			continue
		}
		if best != nil {
			if c := compareVersions(parts, bestParts, true, true); c < 0 || c == 0 && v < *best {
				continue
			}
		}
		best, bestParts = &v, parts
	}
	return best, nil
}

func InsertBaseline(ctx context.Context, s *db.CoreStore, kind, version string) error {
	now := NowTS()
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO release_triage (kind, version, status, created_at, updated_at) VALUES (?, ?, 'empty', ?, ?)", kind, version, now, now)
		return err
	})
}

func InsertVersion(ctx context.Context, s *db.CoreStore, kind, version string, entries []Entry) (bool, error) {
	status := StatusEmpty
	stored := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.Bucket != BucketDropped {
			status = StatusPending
		}
		e.Categories = append([]string{}, e.Categories...)
		e.Rules = append([]string{}, e.Rules...)
		stored = append(stored, e)
	}
	raw, err := serdejson.MarshalString(stored)
	if err != nil {
		return false, err
	}
	now := NowTS()
	return execOne(ctx, s, "INSERT OR IGNORE INTO release_triage (kind, version, status, entries_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		kind, version, status, raw, now, now)
}

func execOne(ctx context.Context, s *db.CoreStore, query string, args ...any) (bool, error) {
	changed := false
	err := s.Write(ctx, func(q db.CoreConn) error {
		n, err := exec(ctx, q, query, args...)
		changed = n == 1
		return err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

func exec(ctx context.Context, q db.CoreConn, query string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

type NotPending struct{ Version string }

func (e *NotPending) Error() string {
	return fmt.Sprintf("release-triage %s 不是 pending，整批沒有標記", e.Version)
}

func MarkDispatched(ctx context.Context, s *db.CoreStore, kind string, versions []string, botID string) (int64, error) {
	now := NowTS()
	var total int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		total = 0
		for _, v := range versions {
			n, err := exec(ctx, q, `UPDATE release_triage SET status = 'dispatched', dispatched_at = ?, updated_at = ?, assigned_bot_id = ?, dispatch_gen = dispatch_gen + 1
              WHERE kind = ? AND version = ? AND status = 'pending'`, now, now, botID, kind, v)
			if err != nil {
				return err
			}
			if n != 1 {
				return &NotPending{Version: v}
			}
			total += n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

type Moved struct {
	Version string
	Status  string
}

func RequeueStale(ctx context.Context, s *db.CoreStore, kind string) ([]Moved, error) {
	cutoff := time.Now().Add(-DispatchStaleHours * time.Hour)
	rows, err := RowsWithStatus(ctx, s, kind, StatusDispatched)
	if err != nil {
		return nil, err
	}
	var moved []Moved
	for _, row := range rows {
		if row.DispatchedAt != nil {
			if t, ok := ParseTime(*row.DispatchedAt); ok && !t.Before(cutoff) {
				continue
			}
		}
		next, ok, err := RequeueSnapshot(ctx, s, row)
		if err != nil {
			return nil, err
		}
		if ok {
			moved = append(moved, Moved{Version: row.Version, Status: next})
		}
	}
	return moved, nil
}

func RequeueSnapshot(ctx context.Context, s *db.CoreStore, snapshot Row) (string, bool, error) {
	next := StatusPending
	if snapshot.Attempts+1 >= MaxAttempts {
		next = StatusFailed
	}
	ok, err := execOne(ctx, s, `UPDATE release_triage SET status = CASE WHEN attempts + 1 >= ? THEN 'failed' ELSE 'pending' END,
                attempts = attempts + 1, dispatched_at = NULL, updated_at = ?
         WHERE kind = ? AND version = ? AND status = 'dispatched' AND dispatch_gen = ? AND dispatched_at IS ?`,
		MaxAttempts, NowTS(), snapshot.Kind, snapshot.Version, snapshot.DispatchGen, nullable(snapshot.DispatchedAt))
	if err != nil || !ok {
		return "", false, err
	}
	return next, true, nil
}

type Binding struct {
	BotID string
	Gen   int64
}

func SaveVerdicts(ctx context.Context, s *db.CoreStore, kind, version string, verdicts map[string]any, next string, binding *Binding) (bool, error) {
	raw, err := serdejson.MarshalSortedString(verdicts)
	if err != nil {
		return false, err
	}
	var bot, gen any
	if binding != nil {
		bot, gen = binding.BotID, binding.Gen
	}
	return execOne(ctx, s, `UPDATE release_triage SET status = ?, verdicts_json = ?, dispatched_at = NULL, publish_error = NULL, updated_at = ?
         WHERE kind = ? AND version = ? AND status IN ('pending','dispatched','failed')
           AND (?6 IS NULL OR (status = 'dispatched' AND assigned_bot_id = ?6 AND dispatch_gen = ?7))`,
		next, raw, NowTS(), kind, version, bot, gen)
}

func SavePublish(ctx context.Context, s *db.CoreStore, kind, version string, issues []IssueRef, status string, note *string) (bool, error) {
	stored := make([]IssueRef, 0, len(issues))
	for _, i := range issues {
		i.EntryIDs = append([]string{}, i.EntryIDs...)
		stored = append(stored, i)
	}
	raw, err := serdejson.MarshalString(stored)
	if err != nil {
		return false, err
	}
	changed := false
	err = s.Write(ctx, func(q db.CoreConn) error {
		n, err := exec(ctx, q, `UPDATE release_triage SET status = ?, issue_numbers_json = ?, publish_error = ?, updated_at = ?
         WHERE kind = ? AND version = ? AND status = 'judged'`, status, raw, nullable(note), NowTS(), kind, version)
		if err != nil {
			return err
		}
		changed = n == 1
		if !changed {
			return nil
		}
		if _, err := exec(ctx, q, "DELETE FROM release_triage_issue_creates WHERE kind = ? AND version = ?", kind, version); err != nil {
			return err
		}
		for _, i := range stored {
			if i.Comment {
				continue
			}
			createdAt, ok := normalizeIssueCreatedAt(i.Created)
			if !ok {
				continue
			}
			if _, err := exec(ctx, q, "INSERT INTO release_triage_issue_creates (kind, version, created_at) VALUES (?, ?, ?)", kind, version, createdAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

func RecordAnalysis(ctx context.Context, s *db.CoreStore, kind, version, model string, failure *string) error {
	analysis, err := serdejson.MarshalSortedString(map[string]any{"source": "api", "model": model, "error": failure})
	if err != nil {
		return err
	}
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `UPDATE release_triage SET verdicts_json = json_set(COALESCE(verdicts_json, '{}'), '$.analysis', json(?)),
        status = CASE WHEN ? IS NOT NULL THEN 'failed' ELSE status END, updated_at = ?
        WHERE kind = ? AND version = ?`, analysis, nullable(failure), NowTS(), kind, version)
		return err
	})
}

func IssueNumbers(ctx context.Context, s *db.CoreStore) (map[int64]bool, error) {
	rows, err := Rows(ctx, s, nil, nil)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for _, r := range rows {
		for _, i := range r.Issues {
			if !(i.Comment && i.URL == "") {
				out[i.Number] = true
			}
		}
	}
	return out, nil
}
