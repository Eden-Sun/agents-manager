package quota

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type CacheRow struct {
	Key       string
	QuotaJSON string
	UpdatedAt string
}

type Cache interface {
	LoadAll(ctx context.Context) ([]CacheRow, error)
	Save(ctx context.Context, key, raw, updatedAt string) error
	Delete(ctx context.Context, key string) error
}

type SQLCache struct {
	DB *sql.DB
}

func tsSQL(col string) string {
	return fmt.Sprintf("COALESCE(strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %s), %s)", col, col)
}

func (c SQLCache) LoadAll(ctx context.Context) ([]CacheRow, error) {
	rows, err := c.DB.QueryContext(ctx, "SELECT key, quota_json, updated_at FROM quota_cache")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CacheRow
	for rows.Next() {
		var r CacheRow
		if err := rows.Scan(db.StrictDests(&r.Key, &r.QuotaJSON, &r.UpdatedAt)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (c SQLCache) Save(ctx context.Context, key, raw, updatedAt string) error {
	sqlText := fmt.Sprintf(`INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, ?, ?)
         ON CONFLICT(key) DO UPDATE SET quota_json=excluded.quota_json, updated_at=excluded.updated_at
         WHERE %s >= %s`, tsSQL("excluded.updated_at"), tsSQL("quota_cache.updated_at"))
	return db.WithWriteTx(ctx, c.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, sqlText, key, raw, updatedAt)
		return err
	})
}

func (c SQLCache) SaveForce(ctx context.Context, key, raw, updatedAt string) error {
	const sqlText = `INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, ?, ?)
         ON CONFLICT(key) DO UPDATE SET quota_json=excluded.quota_json, updated_at=excluded.updated_at`
	return db.WithWriteTx(ctx, c.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, sqlText, key, raw, updatedAt)
		return err
	})
}

func (c SQLCache) Delete(ctx context.Context, key string) error {
	return db.WithWriteTx(ctx, c.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM quota_cache WHERE key = ?", key)
		return err
	})
}
