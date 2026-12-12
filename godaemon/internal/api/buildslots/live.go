package buildslots

import (
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
)

var liveStore atomic.Pointer[db.CoreStore]

func SetLiveStore(store *db.CoreStore) { liveStore.Store(store) }

func storeFor(d *deps.Deps) (*db.CoreStore, error) {
	if store := liveStore.Load(); d.Live && store != nil {
		return store, nil
	}
	return db.NewCoreStore(d.DB)
}

func probeFor(d *deps.Deps) buildcounts.Probe {
	if d.Live {
		return buildcounts.SSHProbe
	}
	return probe
}

func requestForm(w http.ResponseWriter, r *http.Request, required []string, optional ...string) (form, bool) {
	if d := deps.Current(); d == nil || !d.Live {
		f, ok := readForm(r, required, optional...)
		if !ok {
			deps.Proxy(w, r)
		}
		return f, ok
	}
	need, opt := make([]string, len(required)), make([]*string, len(optional))
	params := []axumjson.Param{}
	for i, k := range required {
		params = append(params, axumjson.Need(k, &need[i]))
	}
	for i, k := range optional {
		params = append(params, axumjson.Option(k, &opt[i]))
	}
	rej, err := axumjson.DecodeForm(r, params...)
	if !axumbody.Decoded(w, r, rej, err) {
		return nil, false
	}
	out := form{}
	for i, k := range required {
		out[k] = need[i]
	}
	for i, k := range optional {
		if opt[i] != nil {
			out[k] = *opt[i]
		}
	}
	return out, true
}
