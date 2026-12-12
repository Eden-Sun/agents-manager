package main

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
)

var hostStateNullable = []string{"tools", "identities", "shell_identities", "tools_checked_at", "baseline", "claude_login_expires_at"}

func (c *core) hostsList(context.Context) (any, error) {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		return nil, err
	}
	links, err := c.hosts.sessions.Links()
	if err != nil {
		return nil, err
	}
	flags := hostwire.HostCfgs(cfg.Hosts)
	out := make([]map[string]any, 0, len(links))
	for _, l := range links {
		v := c.hosts.changes.View(l.Name)
		for _, k := range hostStateNullable {
			if _, ok := v[k]; !ok {
				v[k] = nil
			}
		}
		v["shared_session"] = hosts.FlaggedIn(flags, l.Name)
		if l.Name == hosts.LocalHost {
			session := c.hosts.sessions.LocalSession
			v["ssh"], v["ssh_port"], v["ssh_opts"], v["remote_path"] = nil, nil, []string{}, nil
			v["herdr_session"], v["attach_command"] = session, "herdr --session "+session
		} else {
			entry, ok := c.hosts.auth.Resolve(l.Name)
			if !ok {
				continue
			}
			h := entry.Cfg
			v["ssh"], v["ssh_port"], v["ssh_opts"], v["remote_path"] = h.SSH, h.SSHPort, append([]string{}, h.SSHOpts...), h.RemotePath
			v["herdr_session"], v["attach_command"] = h.HerdrSession, remoteAttachCommand(h)
		}
		out = append(out, v)
	}
	return out, nil
}

func remoteAttachCommand(h hosts.HostCfg) string {
	if h.SSHPort == 22 {
		return fmt.Sprintf("herdr --remote %s --session %s", h.SSH, h.HerdrSession)
	}
	return fmt.Sprintf("herdr --remote ssh://%s:%d --session %s", h.SSH, h.SSHPort, h.HerdrSession)
}
