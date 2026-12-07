package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type fileStamp struct {
	modTime time.Time
	size    int64
}

type ExternalAccessFlag struct {
	path  string
	mu    sync.Mutex
	known bool
	stamp fileStamp
	on    bool
}

func NewExternalAccessFlag(dataDir string) *ExternalAccessFlag {
	return &ExternalAccessFlag{path: filepath.Join(dataDir, fileName)}
}

func (f *ExternalAccessFlag) Enabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := os.Stat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		f.known = false
		return false
	}
	if err != nil {
		f.known = false
		return false
	}
	stamp := fileStamp{modTime: info.ModTime(), size: info.Size()}
	if f.known && stamp == f.stamp {
		return f.on
	}
	cfg, err := Load(filepath.Dir(f.path))
	f.known = true
	f.stamp = stamp
	f.on = err == nil && cfg.Server.ExternalAccess != nil && *cfg.Server.ExternalAccess
	return f.on
}
