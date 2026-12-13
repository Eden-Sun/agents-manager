package agyimages

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestImageReadsRejectUndecodableColumnsLikeSqlx(t *testing.T) {
	d := store(t, "")
	ctx := context.Background()
	addImage(t, d, "b1", "aa", 60, "2026-11-20T00:00:00.000Z", "")
	if _, err := d.ExecContext(ctx, "UPDATE agy_images SET sha256=CAST(X'FF' AS TEXT) WHERE sha256='aa'"); err != nil {
		t.Fatal(err)
	}
	if _, err := KnownHashes(ctx, d, "b1"); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("a hash that is not UTF-8: %v, want ErrColumnDecode", err)
	}
	if _, err := d.ExecContext(ctx, "UPDATE agy_images SET sha256='aa'"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, "UPDATE attachments SET local_path=X'2F78' WHERE id='att-aa'"); err != nil {
		t.Fatal(err)
	}
	if _, err := Expired(ctx, d, "2026-11-21T00:00:00.000Z"); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("a BLOB local path: %v, want ErrColumnDecode", err)
	}
	if _, err := d.ExecContext(ctx, "UPDATE attachments SET local_path='/x' WHERE id='att-aa'"); err != nil {
		t.Fatal(err)
	}
	gone, err := Expired(ctx, d, "2026-11-21T00:00:00.000Z")
	if err != nil || len(gone) != 1 || gone[0].LocalPath != "/x" || gone[0].SHA256 != "aa" {
		t.Fatalf("expired = %+v %v", gone, err)
	}
}
