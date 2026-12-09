package ports

import (
	"context"
	"os"
	"time"
)

type SandboxSpec struct {
	Root        string
	Workspace   *os.File
	Command     string
	Timeout     time.Duration
	OutputBytes int
}

type SandboxExecPort interface {
	ModeMarker
	ExecSandboxed(ctx context.Context, spec SandboxSpec) (ExecResult, error)
}
