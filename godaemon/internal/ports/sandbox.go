package ports

import (
	"context"
	"os"
	"time"
)

const (
	sandboxMaxTimeout = 300 * time.Second
	sandboxMaxOutput  = 1024 * 1024
)

type SandboxSpec struct {
	Root        string
	Workspace   *os.File
	Command     string
	Timeout     time.Duration
	OutputBytes int
}

func (s SandboxSpec) Validate() error {
	if s.Timeout <= 0 || s.Timeout > sandboxMaxTimeout || s.OutputBytes < 1 || s.OutputBytes > sandboxMaxOutput {
		return NewPortError(PortInvalidInput, "invalid command limits")
	}
	return nil
}

type SandboxExecPort interface {
	ModeMarker
	ExecSandboxed(ctx context.Context, spec SandboxSpec) (ExecResult, error)
}
