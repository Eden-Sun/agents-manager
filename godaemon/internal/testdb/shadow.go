package testdb

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func openShadow(t *testing.T, seed string) (*db.CoreStore, string, error) {
	t.Helper()
	tpl, err := loadTemplate()
	if err != nil {
		return nil, "", err
	}
	live := t.TempDir()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	if err := errors.Join(os.WriteFile(db.Path(live), tpl, 0o600), os.WriteFile(shadowPath, tpl, 0o600)); err != nil {
		return nil, "", err
	}
	if err := seedInto(shadowPath, seed); err != nil {
		return nil, "", err
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		return nil, "", err
	}
	t.Cleanup(func() { rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		return nil, "", err
	}
	return store, shadowPath, nil
}

func ShadowStore(t *testing.T, seed string) (*db.CoreStore, string) {
	t.Helper()
	store, path, err := openShadow(t, seed)
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}
