package deps

import (
	"context"
	"database/sql"
	"net/http"
)

type Gate interface {
	Enter(ctx context.Context) (leave func(), ok bool)
}

func FollowPool(g Gate, pool *sql.DB) {
	for {
		cur := current.Load()
		if cur == nil || cur.Gate != g {
			return
		}
		next := *cur
		next.DB = pool
		if current.CompareAndSwap(cur, &next) {
			return
		}
	}
}

func DatabaseReady(r *http.Request) bool {
	d := current.Load()
	if d == nil || d.Gate == nil {
		return true
	}
	leave, ok := d.Gate.Enter(r.Context())
	if ok {
		leave()
	}
	return ok
}

func whileReadable(d *Deps, w http.ResponseWriter, r *http.Request, serve func(Deps)) {
	if d.Gate == nil {
		if d.DB == nil {
			d.Upstream.ServeHTTP(w, r)
			return
		}
		serve(*d)
		return
	}
	leave, ok := d.Gate.Enter(r.Context())
	if !ok {
		d.Upstream.ServeHTTP(w, r)
		return
	}
	defer leave()
	if cur := current.Load(); cur != nil && cur.Gate == d.Gate {
		d = cur
	}
	serve(*d)
}
