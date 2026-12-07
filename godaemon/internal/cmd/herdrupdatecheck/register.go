package herdrupdatecheck

import "github.com/Eden-Sun/agents-manager/godaemon/internal/cli"

func init() {
	cli.Register("herdr-update-check", Run)
}
