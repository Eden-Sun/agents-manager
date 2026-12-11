package tools

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LocalConfig struct {
	Root    string
	Limits  Limits
	Sandbox ports.SandboxExecPort
}

func (LocalConfig) String() string { return "<private>" }

func (LocalConfig) GoString() string { return "<private>" }

func (LocalConfig) LogValue() slog.Value { return slog.StringValue("<private>") }

type Local struct {
	editor  *localEditor
	limits  Limits
	sandbox ports.SandboxExecPort
}

func (Local) String() string { return "<private>" }

func (Local) GoString() string { return "<private>" }

func (Local) LogValue() slog.Value { return slog.StringValue("<private>") }

func NewLocal(cfg LocalConfig) (*Local, error) {
	if err := cfg.Limits.Validate(); err != nil {
		return nil, err
	}
	if cfg.Sandbox == nil {
		return nil, errors.New("local tools need a sandbox port")
	}
	editor, err := newLocalEditor(cfg.Root)
	if err != nil {
		return nil, err
	}
	return &Local{editor: editor, limits: cfg.Limits, sandbox: cfg.Sandbox}, nil
}

func (l *Local) Close() error { return l.editor.close() }

func (l *Local) Root() string { return l.editor.root }

func (l *Local) Workspace() *os.File { return l.editor.dir }

func (l *Local) Execute(ctx context.Context, call Call) (string, error) {
	if ctx.Err() != nil {
		return "", errors.New("cancelled")
	}
	switch call.Name {
	case "bash":
		if restart, ok := call.Input["restart"].(bool); ok && restart {
			return "", errors.New("persistent shell restart is unsupported")
		}
		command, ok := call.Input["command"].(string)
		if !ok {
			return "", errors.New("missing command")
		}
		return l.bash(ctx, command)
	case editorTool:
		return l.editor.execute(call.Input)
	default:
		return "", errors.New("unsupported tool")
	}
}

func (l *Local) bash(ctx context.Context, command string) (string, error) {
	if err := l.limits.Validate(); err != nil {
		return "", err
	}
	if v := killguard.CheckCommand(command); v.Denied {
		return "", errors.New(v.Reason)
	}
	if len(command) > maxCommand {
		return "", errors.New("command is too large")
	}
	if ctx.Err() != nil {
		return "", errors.New("cancelled")
	}
	res, err := l.sandbox.ExecSandboxed(ctx, ports.SandboxSpec{
		Root:        l.editor.root,
		Workspace:   l.editor.dir,
		Command:     command,
		Timeout:     l.limits.Timeout,
		OutputBytes: l.limits.OutputBytes,
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("cancelled")
		}
		var pe *ports.PortError
		if errors.As(err, &pe) && pe.Message != "" {
			return "", errors.New(pe.Message)
		}
		return "", errors.New("isolated command could not start")
	}
	body := lossyUTF8([]byte(res.Stdout)) + lossyUTF8([]byte(res.Stderr))
	if res.ExitCode != 0 {
		return "", errors.New("command failed: " + body)
	}
	return body, nil
}
