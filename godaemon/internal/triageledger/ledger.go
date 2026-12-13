package triageledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/strictjson"
)

const supervisorID = "AGM"

const columns = "kind, version, status, entries_json, verdicts_json, issue_numbers_json, dispatched_at, assigned_bot_id, dispatch_gen, attempts, publish_error, created_at, updated_at"

type Entry struct {
	ID         string   `json:"id"`
	Text       string   `json:"text"`
	Bucket     string   `json:"bucket"`
	Categories []string `json:"categories"`
	Rules      []string `json:"rules"`
}

type IssueRef struct {
	Marker   string   `json:"marker"`
	EntryIDs []string `json:"entry_ids"`
	Number   int64    `json:"number"`
	URL      string   `json:"url"`
	Created  string   `json:"created_at"`
	Comment  bool     `json:"comment"`
}

type Row struct {
	Kind          string          `json:"kind"`
	Version       string          `json:"version"`
	Status        string          `json:"status"`
	Entries       []Entry         `json:"entries"`
	Verdicts      json.RawMessage `json:"verdicts"`
	Issues        []IssueRef      `json:"issues"`
	DispatchedAt  *string         `json:"dispatched_at"`
	AssignedBotID *string         `json:"assigned_bot_id"`
	DispatchGen   int64           `json:"dispatch_gen"`
	Attempts      int64           `json:"attempts"`
	PublishError  *string         `json:"publish_error"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
}

func bucketOK(s string) bool {
	switch s {
	case "kept", "dropped", "unmatched":
		return true
	}
	return false
}

func statusOK(s string) bool {
	switch s {
	case "pending", "dispatched", "judged", "published", "empty", "failed":
		return true
	}
	return false
}

type rawRow struct {
	kind, version, status          string
	entries, issues                string
	verdicts                       sql.NullString
	dispatchedAt, assigned, pubErr sql.NullString
	dispatchGen, attempts          int64
	createdAt, updatedAt           string
}

type cachedRow struct {
	raw rawRow
	row Row
}

var (
	cacheMu sync.Mutex
	cacheDB *sql.DB
	cache   = map[string]cachedRow{}
)

type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func List(ctx context.Context, db *sql.DB, kind, version *string) ([]Row, error) {
	raws, err := queryRaw(ctx, db, listSQL, nullable(kind), nullable(version))
	if err != nil {
		return nil, err
	}
	out, err := decodeRows(db, raws, kind == nil && version == nil)
	if err != nil {
		return nil, err
	}
	sortRows(out)
	return out, nil
}

const listSQL = "SELECT " + columns + " FROM release_triage WHERE (?1 IS NULL OR kind = ?1) AND (?2 IS NULL OR version = ?2)"

func queryRaw(ctx context.Context, q Querier, query string, args ...any) ([]rawRow, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var raws []rawRow
	for rows.Next() {
		var rr rawRow
		if err := rows.Scan(db.StrictDests(&rr.kind, &rr.version, &rr.status, &rr.entries, &rr.verdicts, &rr.issues, &rr.dispatchedAt, &rr.assigned, &rr.dispatchGen, &rr.attempts, &rr.pubErr, &rr.createdAt, &rr.updatedAt)...); err != nil {
			return nil, err
		}
		raws = append(raws, rr)
	}
	return raws, rows.Err()
}

func sortRows(out []Row) {
	sort.SliceStable(out, func(i, j int) bool {
		a, aok := ParseVersion(out[i].Version)
		b, bok := ParseVersion(out[j].Version)
		if c := compareVersions(b, a, bok, aok); c != 0 {
			return c < 0
		}
		return out[i].Kind < out[j].Kind
	})
}

func decodeRows(db *sql.DB, raws []rawRow, whole bool) ([]Row, error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if cacheDB != db {
		cacheDB = db
		cache = map[string]cachedRow{}
	}
	next := make(map[string]cachedRow, len(raws))
	out := make([]Row, 0, len(raws))
	for _, raw := range raws {
		key := raw.kind + "\x00" + raw.version
		if c, ok := cache[key]; ok && c.raw == raw {
			next[key] = c
			out = append(out, c.row)
			continue
		}
		r, err := decodeRaw(raw)
		if err != nil {
			return nil, err
		}
		next[key] = cachedRow{raw: raw, row: r}
		out = append(out, r)
	}
	if whole {
		cache = next
	} else {
		for k, c := range next {
			cache[k] = c
		}
	}
	return out, nil
}

func decodeRaw(raw rawRow) (Row, error) {
	r := Row{Kind: raw.kind, Version: raw.version, Status: raw.status, DispatchGen: raw.dispatchGen, Attempts: raw.attempts, CreatedAt: raw.createdAt, UpdatedAt: raw.updatedAt}
	if !statusOK(r.Status) {
		return Row{}, fmt.Errorf("%s %s 的 status 不認得：%s", r.Kind, r.Version, r.Status)
	}
	var err error
	if r.Entries, err = decodeEntries(raw.entries); err != nil {
		return Row{}, fmt.Errorf("%s %s 的 entries_json 壞了：%w", r.Kind, r.Version, err)
	}
	if r.Issues, err = decodeArray[IssueRef](raw.issues, "marker", "entry_ids", "number", "created_at"); err != nil {
		return Row{}, fmt.Errorf("%s %s 的 issue_numbers_json 壞了：%w", r.Kind, r.Version, err)
	}
	if raw.verdicts.Valid {
		if !json.Valid([]byte(raw.verdicts.String)) {
			return Row{}, fmt.Errorf("%s %s 的 verdicts_json 壞了", r.Kind, r.Version)
		}
		r.Verdicts = json.RawMessage(raw.verdicts.String)
	}
	r.DispatchedAt = nullStr(raw.dispatchedAt)
	r.AssignedBotID = nullStr(raw.assigned)
	r.PublishError = nullStr(raw.pubErr)
	return r, nil
}

func SeesAll(ctx context.Context, conn *sql.DB, bot string) (all bool, decided bool, err error) {
	var sup sql.NullString
	err = conn.QueryRowContext(ctx, "SELECT bot_id FROM supervisors WHERE id = ?", supervisorID).Scan(db.StrictDests(&sup)...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if sup.Valid && sup.String == bot {
		return true, true, nil
	}
	var resp sql.NullString
	err = conn.QueryRowContext(ctx, "SELECT bot_id FROM supervisor_roles WHERE role = 'responder'").Scan(db.StrictDests(&resp)...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return resp.Valid && resp.String == bot, true, nil
}

func BotWithin(ctx context.Context, q Querier, caller, root string) (bool, error) {
	if caller == root {
		return true, nil
	}
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE up(id, parent, depth) AS (
           SELECT id, parent_bot_id, 0 FROM bots WHERE id = ?1
           UNION ALL
           SELECT b.id, b.parent_bot_id, up.depth + 1 FROM bots b JOIN up ON b.id = up.parent
            WHERE up.depth < 32
         )
         SELECT 1 FROM up WHERE parent = ?2 LIMIT 1`, caller, root)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()
	return found, rows.Err()
}

func CmpTS(a, b string) int {
	ta, aok := parseTS(a)
	tb, bok := parseTS(b)
	if aok && bok {
		switch {
		case ta.Before(tb):
			return -1
		case ta.After(tb):
			return 1
		}
		return 0
	}
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func parseTS(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func nullStr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	v := n.String
	return &v
}

func decodeEntries(raw string) ([]Entry, error) {
	entries, err := decodeArray[Entry](raw, "id", "text", "bucket", "categories", "rules")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !bucketOK(e.Bucket) {
			return nil, fmt.Errorf("bucket 不認得：%s", e.Bucket)
		}
	}
	return entries, nil
}

func decodeArray[T any](raw string, keys ...string) ([]T, error) {
	var elems []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &elems); err != nil {
		return nil, err
	}
	if elems == nil {
		return nil, fmt.Errorf("不是陣列")
	}
	out := make([]T, 0, len(elems))
	for _, el := range elems {
		if _, err := strictjson.Object(el, keys...); err != nil {
			return nil, err
		}
		var v T
		if err := json.Unmarshal(el, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
