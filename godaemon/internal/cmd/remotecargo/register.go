package remotecargo

import "github.com/Eden-Sun/agents-manager/godaemon/internal/cli"

func init() {
	cli.Register("remote-cargo", Run)
}
