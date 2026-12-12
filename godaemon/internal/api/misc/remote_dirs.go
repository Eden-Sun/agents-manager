package misc

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type RemoteShell func(ctx context.Context, host, script string) (out string, known bool, err error)

var remoteShell atomic.Pointer[RemoteShell]

func SetRemoteShell(run RemoteShell) {
	if run == nil {
		remoteShell.Store(nil)
		return
	}
	remoteShell.Store(&run)
}

func onRemote(w http.ResponseWriter, r *http.Request, d deps.Deps, host, script string, done func(out string) error) {
	run := remoteShell.Load()
	if !d.Live || run == nil {
		deps.Proxy(w, r)
		return
	}
	out, known, err := (*run)(r.Context(), host, script)
	if !known {
		apierr.JSON(w, http.StatusNotFound, map[string]any{"error": "not_found", "what": "host"})
		return
	}
	if err == nil {
		err = done(out)
	}
	if err != nil {
		apierr.Upstream(err).Write(w)
	}
}

func remoteListDirs(w http.ResponseWriter, r *http.Request, d deps.Deps, host string, dir *string, hidden bool) {
	target := ""
	if dir != nil {
		target = *dir
	}
	onRemote(w, r, d, host, hosts.DirListScript(target, dir != nil, hidden), func(out string) error {
		listing, err := hosts.ParseDirListing(out, hidden)
		if err == nil {
			apierr.JSON(w, http.StatusOK, listing)
		}
		return err
	})
}

func remoteMakeDir(w http.ResponseWriter, r *http.Request, d deps.Deps, host string, b mkdirBody) {
	name, e := checkNewDirName(b.Name)
	if e != nil {
		e.Write(w)
		return
	}
	parent := "~"
	if b.Parent != nil && strings.TrimSpace(*b.Parent) != "" {
		parent = strings.TrimSpace(*b.Parent)
	}
	onRemote(w, r, d, host, hosts.MakeDirScript(parent, name), func(out string) error {
		made, err := hosts.ParseMakeDir(out)
		if err != nil {
			return err
		}
		if made.Exists {
			writeDirExists(w, name, parent)
			return nil
		}
		apierr.JSON(w, http.StatusOK, map[string]any{"path": made.Path, "name": name, "parent": path.Dir(made.Path)})
		return nil
	})
}

func writeDirExists(w http.ResponseWriter, name, parent string) {
	apierr.JSON(w, http.StatusConflict, map[string]any{
		"error":   "conflict",
		"reason":  "already_exists",
		"name":    name,
		"parent":  parent,
		"message": "`" + name + "` already exists in " + parent + "; pick another name or choose that folder",
	})
}

func mkdirRequest(w http.ResponseWriter, r *http.Request, d deps.Deps) (mkdirBody, bool) {
	if !d.Live {
		b, ok := decodeMkdirBody(r)
		if !ok {
			deps.Proxy(w, r)
		}
		return b, ok
	}
	var in struct {
		Host   *string `json:"host"`
		Parent *string `json:"parent"`
		Name   string  `json:"name"`
	}
	ok := axumbody.Read(w, r, &in)
	return mkdirBody{Host: in.Host, Parent: in.Parent, Name: in.Name}, ok
}

func dirsRequest(w http.ResponseWriter, r *http.Request, d deps.Deps) (host string, dir *string, hidden, ok bool) {
	var h, show *string
	if d.Live {
		ok = axumbody.Query(w, r, axumjson.Option("path", &dir), axumjson.Option("host", &h), axumjson.Option("hidden", &show))
	} else if q, valid := validQuery(r); valid {
		ok = true
		for name, dst := range map[string]**string{"path": &dir, "host": &h, "hidden": &show} {
			if q.Has(name) {
				v := q.Get(name)
				*dst = &v
			}
		}
	} else {
		deps.Proxy(w, r)
	}
	hidden = show != nil && (*show == "1" || *show == "true" || *show == "yes")
	return resolveHost(h), dir, hidden, ok
}

func validModelMode(w http.ResponseWriter, r *http.Request, d deps.Deps) bool {
	if d.Live {
		var any json.RawMessage
		return axumbody.Read(w, r, &any)
	}
	if !validJSONValue(r) {
		deps.Proxy(w, r)
		return false
	}
	return true
}
