package ports

import "context"

type SSHMaster interface {
	Pid() int
	Done() <-chan struct{}
	Kill()
}

type SSHPort interface {
	ModeMarker
	StartMaster(ctx context.Context, host string, args []string) (SSHMaster, error)
	Control(ctx context.Context, args []string) ([]byte, error)
}
