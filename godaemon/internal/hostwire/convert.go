package hostwire

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func HostCfgs(in []config.HostCfg) []hosts.HostCfg {
	out := make([]hosts.HostCfg, 0, len(in))
	for _, h := range in {
		out = append(out, hosts.HostCfg{
			Name: h.Name, SSH: h.SSH, SSHPort: h.SSHPort, SSHOpts: h.SSHOpts, HerdrSession: h.HerdrSession,
			RemotePath: h.RemotePath, DaemonURL: h.DaemonURL, SharedSession: h.SharedSession,
		})
	}
	return out
}
