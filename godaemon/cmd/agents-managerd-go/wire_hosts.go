package main

import (
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type hostsWiring struct {
	auth  *hostauth.Manager
	tools *tools.Cache
	conns *hostConns
}

func wireHosts(c *core) error {
	home, _ := os.UserHomeDir()
	auth := hostauth.New(home, hostauth.Hooks{})
	auth.SetExec(c.rt.HostExec)
	c.hosts = hostsWiring{auth: auth, tools: tools.NewCache()}
	conns, err := wireHostConns(c, auth, c.hosts.tools)
	if err != nil {
		return err
	}
	c.hosts.conns = conns
	return nil
}
