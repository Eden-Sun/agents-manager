package db

import (
	"database/sql"
	"path/filepath"
	"sync"
)

func dirKey(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

var sharedRW struct {
	sync.Mutex
	byDir map[string]*sql.DB
}

func SharedRW(dataDir string) (*sql.DB, error) {
	sharedRW.Lock()
	defer sharedRW.Unlock()
	key := dirKey(dataDir)
	if w := sharedRW.byDir[key]; w != nil {
		return w, nil
	}
	w, err := OpenRW(dataDir)
	if err != nil {
		return nil, err
	}
	if sharedRW.byDir == nil {
		sharedRW.byDir = map[string]*sql.DB{}
	}
	sharedRW.byDir[key] = w
	return w, nil
}

func CloseSharedRW(dataDir string) {
	sharedRW.Lock()
	key := dirKey(dataDir)
	w := sharedRW.byDir[key]
	delete(sharedRW.byDir, key)
	sharedRW.Unlock()
	if w != nil {
		_ = w.Close()
	}
}
