package testdb

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type shadowImage struct {
	once   sync.Once
	live   []byte
	shadow []byte
	err    error
}

var shadowImages sync.Map

func buildShadowImage(t *testing.T, seed string) ([]byte, []byte, error) {
	live, _ := Fresh(t, seed)
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		return nil, nil, err
	}
	_, err = src.Exec("VACUUM INTO '" + shadowPath + "'")
	if err = errors.Join(err, src.Close()); err != nil {
		return nil, nil, err
	}
	liveBytes, err := os.ReadFile(db.Path(live))
	if err != nil {
		return nil, nil, err
	}
	shadowBytes, err := os.ReadFile(shadowPath)
	return liveBytes, shadowBytes, err
}

func ShadowStore(t *testing.T, seed string) (*db.CoreStore, string) {
	t.Helper()
	v, _ := shadowImages.LoadOrStore(seed, &shadowImage{})
	img := v.(*shadowImage)
	img.once.Do(func() {
		img.err = errors.New("shadow 範本建立中途中止")
		img.live, img.shadow, img.err = buildShadowImage(t, seed)
	})
	if img.err != nil {
		t.Fatal(img.err)
	}
	live := t.TempDir()
	if err := os.WriteFile(db.Path(live), img.live, 0o600); err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	if err := os.WriteFile(shadowPath, img.shadow, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return store, shadowPath
}
