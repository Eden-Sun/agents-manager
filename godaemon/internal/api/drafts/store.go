package drafts

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	maxTextBytes     = 256 * 1024
	maxKeyLen        = 128
	maxClientIDBytes = 64
)

type draft struct {
	Key       string `json:"key"`
	Text      string `json:"text"`
	Rev       int64  `json:"rev"`
	UpdatedAt string `json:"updated_at"`
}

const liveTarget = `(substr(?1, 1, 6) = 'shell:'
	OR EXISTS (SELECT 1 FROM bots b JOIN projects p ON p.id = b.project_id
	           WHERE substr(?1, 1, 4) = 'bot:' AND b.id = substr(?1, 5) AND b.deleted_at IS NULL AND p.deleted_at IS NULL)
	OR EXISTS (SELECT 1 FROM projects p WHERE substr(?1, 1, 6) = 'group:' AND p.id = substr(?1, 7) AND p.deleted_at IS NULL))`

const clearDraftSQL = `UPDATE composer_drafts SET text = '', rev = rev + 1, updated_at = ? WHERE key = ? AND text <> ''
             RETURNING key, text, rev, updated_at`

var afterNoop = func() {}

func isASCIIAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func onlyChars(s, punct string) bool {
	return s != "" && strings.IndexFunc(s, func(c rune) bool {
		return !isASCIIAlnum(c) && !strings.ContainsRune(punct, c)
	}) < 0
}

func validKey(key string) bool {
	if len(key) > maxKeyLen {
		return false
	}
	if rest, ok := strings.CutPrefix(key, "shell:"); ok {
		host, pane, found := strings.Cut(rest, "/")
		return found && onlyChars(host, "-_.:@+") && onlyChars(pane, "-_.:@+")
	}
	id, ok := strings.CutPrefix(key, "bot:")
	if !ok {
		id, ok = strings.CutPrefix(key, "group:")
	}
	return ok && onlyChars(id, "-_.")
}

func scanDraft(row *sql.Row) (*draft, error) {
	var d draft
	err := row.Scan(db.StrictDests(&d.Key, &d.Text, &d.Rev, &d.UpdatedAt)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func putInTx(ctx context.Context, tx *sql.Tx, key, text, now string) (*draft, bool, error) {
	var written *draft
	var err error
	if text == "" {
		written, err = scanDraft(tx.QueryRowContext(ctx, clearDraftSQL, now, key))
	} else {
		written, err = scanDraft(tx.QueryRowContext(ctx,
			`INSERT INTO composer_drafts (key, text, rev, updated_at) SELECT ?1, ?2, 1, ?3 WHERE `+liveTarget+`
			 ON CONFLICT(key) DO UPDATE SET text = excluded.text, rev = composer_drafts.rev + 1, updated_at = excluded.updated_at
			 WHERE composer_drafts.text <> excluded.text
			 RETURNING key, text, rev, updated_at`, key, text, now))
	}
	if err != nil || written != nil {
		return written, written != nil, err
	}
	afterNoop()
	if text != "" {
		var live bool
		if err := tx.QueryRowContext(ctx, "SELECT "+liveTarget, key).Scan(db.StrictDests(&live)...); err != nil || !live {
			return nil, false, err
		}
	}
	current, err := scanDraft(tx.QueryRowContext(ctx, "SELECT key, text, rev, updated_at FROM composer_drafts WHERE key = ?", key))
	return current, false, err
}
