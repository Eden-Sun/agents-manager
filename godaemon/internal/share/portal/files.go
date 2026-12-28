package portal

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const (
	ListRequestsPerShare = 4
	defaultListQueueWait = 60 * time.Second
	isoLayout            = "2006-01-02T15:04:05.000Z"
	chronoMinSecs        = -8334601228800
	chronoMaxSecs        = 8210266876799
)

type ShareFile struct {
	Name     string
	Size     uint64
	Modified int64
	Landed   int64
	Version  string
}

type ListResult int

const (
	ListUnavailable ListResult = iota
	ListOK
	ListNotFound
	ListNotWired
)

type listLock struct {
	ch   chan struct{}
	refs int
}

type listTurns struct {
	mu        sync.Mutex
	locks     map[string]*listLock
	admission *PerShareSlots
	wait      time.Duration
}

func newListTurns() *listTurns {
	return &listTurns{locks: map[string]*listLock{}, admission: NewPerShareSlots(ListRequestsPerShare), wait: defaultListQueueWait}
}

func (l *listTurns) held(bot string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.locks[bot]
	return ok
}

func (l *listTurns) drop(bot string, lk *listLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lk.refs--
	if lk.refs == 0 && l.locks[bot] == lk {
		delete(l.locks, bot)
	}
}

func (l *listTurns) take(ctx context.Context, bot string) (func(), bool) {
	admitted, ok := l.admission.TryAcquire(bot)
	if !ok {
		return nil, false
	}
	l.mu.Lock()
	lk := l.locks[bot]
	if lk == nil {
		lk = &listLock{ch: make(chan struct{}, 1)}
		l.locks[bot] = lk
	}
	lk.refs++
	l.mu.Unlock()
	t := time.NewTimer(l.wait)
	defer t.Stop()
	select {
	case lk.ch <- struct{}{}:
		return func() {
			<-lk.ch
			l.drop(bot, lk)
			admitted.Release()
		}, true
	case <-t.C:
	case <-ctx.Done():
	}
	l.drop(bot, lk)
	admitted.Release()
	return nil, false
}

func (p *Portal) files(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	botID, ok := p.botFor(w, r, token)
	if !ok {
		return
	}
	done, ok := p.lists.take(r.Context(), botID)
	if !ok {
		tooMany(w, 5, "list_per_share")
		return
	}
	defer done()
	g, f := p.authorityLock(r.Context(), token, botID)
	if f != authOK {
		writeAuthFail(w, f)
		return
	}
	g.Unlock()
	raceHit("share_io_after_authority_released", botID)
	now := uint64(max(time.Now().Unix(), 0))
	listed, res := p.d.Env.ListShareFiles(r.Context(), botID, now)
	switch res {
	case ListOK:
	case ListNotFound:
		notFound(w)
		return
	case ListNotWired:
		notWired(w, "share host")
		return
	case ListUnavailable:
		slog.Warn("share outbox listing unavailable", "bot", botID)
		unavailable(w)
		return
	default:
		slog.Warn("share outbox listing unavailable", "bot", botID)
		unavailable(w)
		return
	}
	out := make([]any, 0, len(listed))
	svgs := make([]core.SvgListFile, 0)
	for _, f := range listed {
		var modifiedAt any
		var at string
		if f.Modified >= chronoMinSecs && f.Modified <= chronoMaxSecs {
			at = time.Unix(f.Modified, 0).UTC().Format(isoLayout)
			modifiedAt = at
		}
		var landedAt any
		if f.Landed >= chronoMinSecs && f.Landed <= chronoMaxSecs {
			landedAt = time.Unix(f.Landed, 0).UTC().Format(isoLayout)
		}
		out = append(out, map[string]any{"name": f.Name, "size": f.Size, "modified_at": modifiedAt, "landed_at": landedAt, "version": f.Version})
		size := int64(-1)
		if f.Size <= 1<<63-1 {
			size = int64(f.Size)
		}
		svgs = append(svgs, core.SvgListFile{Name: f.Name, Size: &size, ModifiedAt: at, Version: f.Version})
	}
	if p.d.SvgCheck != nil {
		p.d.SvgCheck(botID, svgs)
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out})
}

func (a SiteAttachments) ListShareFiles(ctx context.Context, botID string, now uint64) ([]ShareFile, ListResult) {
	if a.Store == nil || a.Sites == nil {
		return nil, ListUnavailable
	}
	site, err := admin.Resolve(ctx, a.Sites, botID)
	switch {
	case errors.Is(err, admin.ErrNotShareBot):
	case errors.Is(err, admin.ErrNotWired):
		return nil, ListNotWired
	case err != nil:
		return nil, ListUnavailable
	case site.Remote != nil:
		entries, err := site.Remote.OutboxList(ctx, now)
		if err != nil {
			slog.Warn("remote share outbox listing unavailable", "bot", botID, "error", err)
			return nil, ListUnavailable
		}
		out := make([]ShareFile, 0, len(entries))
		for _, e := range entries {
			out = append(out, ShareFile{Name: e.Name, Size: e.Size, Modified: int64(e.Modified), Landed: int64(max(e.Modified, e.Changed)), Version: e.Version})
		}
		return out, ListOK
	}
	if _, ok := outbox.DirFor(a.DataDir, botID); !ok {
		return nil, ListNotFound
	}
	dir, exists, err := outbox.OpenShareDir(a.DataDir, botID)
	if err != nil {
		return nil, ListUnavailable
	}
	if !exists {
		return []ShareFile{}, ListOK
	}
	defer dir.Close()
	entries, ok := outbox.ScanChecked(dir)
	if !ok {
		return nil, ListUnavailable
	}
	out := make([]ShareFile, 0, len(entries))
	for _, e := range entries {
		out = append(out, ShareFile{Name: e.Name, Size: e.Size, Modified: e.Modified, Landed: e.Landed, Version: e.Version})
	}
	return out, ListOK
}
