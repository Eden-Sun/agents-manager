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
	byRaw map[string]string
}

func sharedKeyLocked(dataDir string) (string, bool) {
	if key, ok := sharedRW.byRaw[dataDir]; ok {
		return key, true
	}
	return dirKey(dataDir), false
}

func SharedRW(dataDir string) (*sql.DB, error) {
	sharedRW.Lock()
	defer sharedRW.Unlock()
	key, known := sharedKeyLocked(dataDir)
	if w := sharedRW.byDir[key]; w != nil {
		return w, nil
	}
	if known {
		key = dirKey(dataDir)
	}
	w, err := OpenRW(dataDir)
	if err != nil {
		return nil, err
	}
	if sharedRW.byDir == nil {
		sharedRW.byDir = map[string]*sql.DB{}
	}
	if sharedRW.byRaw == nil {
		sharedRW.byRaw = map[string]string{}
	}
	sharedRW.byDir[key] = w
	sharedRW.byRaw[dataDir] = key
	return w, nil
}

func takeSharedRW(dataDir string) *sql.DB {
	sharedRW.Lock()
	defer sharedRW.Unlock()
	key, _ := sharedKeyLocked(dataDir)
	w := sharedRW.byDir[key]
	delete(sharedRW.byDir, key)
	for raw, k := range sharedRW.byRaw {
		if k == key {
			delete(sharedRW.byRaw, raw)
		}
	}
	return w
}

func CloseSharedRW(dataDir string) {
	if w := takeSharedRW(dataDir); w != nil {
		_ = w.Close()
	}
}
