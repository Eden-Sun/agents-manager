package db

import (
	"database/sql"
	"sync"
)

var sharedRW struct {
	sync.Mutex
	byDir map[string]*sql.DB
}

func SharedRW(dataDir string) (*sql.DB, error) {
	sharedRW.Lock()
	defer sharedRW.Unlock()
	if w := sharedRW.byDir[dataDir]; w != nil {
		return w, nil
	}
	w, err := OpenRW(dataDir)
	if err != nil {
		return nil, err
	}
	if sharedRW.byDir == nil {
		sharedRW.byDir = map[string]*sql.DB{}
	}
	sharedRW.byDir[dataDir] = w
	return w, nil
}

func CloseSharedRW(dataDir string) {
	sharedRW.Lock()
	w := sharedRW.byDir[dataDir]
	delete(sharedRW.byDir, dataDir)
	sharedRW.Unlock()
	if w != nil {
		_ = w.Close()
	}
}
