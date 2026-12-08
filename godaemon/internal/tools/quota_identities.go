package tools

import (
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type QuotaIdentities struct {
	Cache  *Cache
	Config func() []Identity
}

var _ qm.Identities = QuotaIdentities{}

func (q QuotaIdentities) IdentityForHost(host, name string) (qm.IdentityCfg, bool) {
	cached, known := q.Cache.snapshot(host)
	list := IdentitiesForHost(q.Config(), host, cached.ShellIdentities, known)
	id, ok := IdentityForHost(list, name)
	if !ok {
		return qm.IdentityCfg{}, false
	}
	return qm.IdentityCfg{Name: id.Name, Kind: id.Kind, Env: id.Env}, true
}

func (q QuotaIdentities) HostToolsDetected(host string) bool {
	_, known := q.Cache.snapshot(host)
	return known
}
