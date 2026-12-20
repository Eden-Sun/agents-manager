package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	reopenEvery   = time.Second
	verifyTimeout = 2 * time.Second
)

var errReplaced = errors.New("資料庫檔已被換成另一個檔")

type Watched struct {
	dataDir     string
	swapped     func(*sql.DB)
	reopenEvery time.Duration

	mu        sync.Mutex
	pools     []*servedPool
	trusted   bool
	problem   string
	nextTry   time.Time
	reopening bool
	closed    bool
	work      sync.WaitGroup
}

type servedPool struct {
	ro     *sql.DB
	rw     *sql.DB
	file   os.FileInfo
	leases int
}

func OpenWatched(dataDir string, swapped func(*sql.DB)) *Watched {
	w := &Watched{dataDir: dataDir, swapped: swapped, reopenEvery: reopenEvery}
	first, err := openServed(dataDir)
	if err != nil {
		w.distrust(err)
		return w
	}
	w.pools, w.trusted = []*servedPool{first}, true
	return w
}

func openServed(dataDir string) (*servedPool, error) {
	before, err := statDB(dataDir)
	if err != nil {
		return nil, err
	}
	ro, err := Open(dataDir)
	if err != nil {
		return nil, err
	}
	p := &servedPool{ro: ro, file: before}
	if err := p.sameFile(dataDir); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func statDB(dataDir string) (os.FileInfo, error) {
	info, err := os.Stat(Path(dataDir))
	if err != nil {
		return nil, fmt.Errorf("開啟唯讀資料庫：%w", err)
	}
	return info, nil
}

func (p *servedPool) sameFile(dataDir string) error {
	now, err := statDB(dataDir)
	if err != nil {
		return err
	}
	if !os.SameFile(now, p.file) {
		return errReplaced
	}
	return nil
}

func (p *servedPool) verify(ctx context.Context, dataDir string) error {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	var version int64
	if err := p.ro.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("讀 user_version：%w", err)
	}
	if version != schemaguard.PinnedVersion {
		if err := schemaguard.Check(ctx, p.ro); err != nil {
			return fmt.Errorf("schema 守門未通過 %s：%w", Path(dataDir), err)
		}
	}
	return p.sameFile(dataDir)
}

func (p *servedPool) close() {
	_ = p.ro.Close()
	if p.rw != nil {
		_ = p.rw.Close()
		lanes.Delete(p.rw)
	}
}

func (w *Watched) Pool() *sql.DB {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pools) == 0 {
		return nil
	}
	return w.pools[len(w.pools)-1].ro
}

func (w *Watched) Enter(ctx context.Context) (func(), bool) {
	w.mu.Lock()
	if !w.trusted {
		w.startReopen()
		w.mu.Unlock()
		return nil, false
	}
	p := w.pools[len(w.pools)-1]
	p.leases++
	w.mu.Unlock()
	leave := sync.OnceFunc(func() { w.leave(p) })
	err := p.verify(ctx, w.dataDir)
	if err == nil {
		return leave, true
	}
	if ctx.Err() == nil {
		w.fail(p, err)
	}
	leave()
	return nil, false
}

func (w *Watched) leave(p *servedPool) {
	w.mu.Lock()
	p.leases--
	idle := w.drained()
	w.mu.Unlock()
	for _, old := range idle {
		old.close()
	}
}

func (w *Watched) fail(p *servedPool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.trusted || p != w.pools[len(w.pools)-1] {
		return
	}
	w.distrust(err)
	w.nextTry = time.Time{}
	w.startReopen()
}

func (w *Watched) distrust(err error) {
	w.trusted = false
	if why := err.Error(); why != w.problem {
		w.problem = why
		slog.Warn("資料庫守門未通過，Go 接手的請求全部轉給 Rust", "error", err)
	}
}

func (w *Watched) startReopen() {
	if w.closed || w.reopening || time.Now().Before(w.nextTry) {
		return
	}
	w.reopening = true
	w.work.Add(1)
	go func() {
		defer gosafe.Recover("db.Watched.startReopen")
		w.reopen()
	}()
}

func (w *Watched) reopen() {
	defer w.work.Done()
	fresh, err := openServed(w.dataDir)
	var rw *sql.DB
	if err == nil {
		rw = detachSharedRW(w.dataDir)
	}
	w.mu.Lock()
	w.reopening = false
	w.nextTry = time.Now().Add(w.reopenEvery)
	if err != nil {
		w.distrust(err)
		w.mu.Unlock()
		return
	}
	if n := len(w.pools); n > 0 {
		w.pools[n-1].rw = rw
	} else {
		fresh.rw = rw
	}
	w.pools = append(w.pools, fresh)
	w.trusted, w.problem = true, ""
	slog.Info("資料庫守門通過，恢復由 Go 處理已接手的請求")
	w.swapped(fresh.ro)
	idle := w.drained()
	w.mu.Unlock()
	for _, old := range idle {
		old.close()
	}
}

func (w *Watched) drained() []*servedPool {
	n := 0
	for n < len(w.pools)-1 && w.pools[n].leases == 0 {
		n++
	}
	idle := w.pools[:n:n]
	w.pools = w.pools[n:]
	return idle
}

func (w *Watched) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.work.Wait()
	w.mu.Lock()
	all := w.pools
	w.pools, w.trusted = nil, false
	w.mu.Unlock()
	for _, p := range all {
		p.close()
	}
}

func detachSharedRW(dataDir string) *sql.DB {
	sharedRW.Lock()
	defer sharedRW.Unlock()
	key := dirKey(dataDir)
	rw := sharedRW.byDir[key]
	delete(sharedRW.byDir, key)
	return rw
}
