package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const editorTool = "str_replace_based_edit_tool"

type RemoteConfig struct {
	Host       ports.HostID
	Fence      ports.HostFence
	Root       string
	RemotePath string
	Limits     Limits
	Exec       ports.HostExecPort
	Connected  func() bool
}

func (RemoteConfig) String() string {
	return "<private>"
}

func (RemoteConfig) GoString() string {
	return "<private>"
}

func (RemoteConfig) LogValue() slog.Value {
	return slog.StringValue("<private>")
}

type Remote struct {
	cfg  RemoteConfig
	root string
}

func (Remote) String() string {
	return "<private>"
}

func (Remote) GoString() string {
	return "<private>"
}

func (Remote) LogValue() slog.Value {
	return slog.StringValue("<private>")
}

func NewRemote(cfg RemoteConfig) (*Remote, error) {
	if err := cfg.Limits.Validate(); err != nil {
		return nil, err
	}
	root, err := normalizeRoot(cfg.Root)
	if err != nil {
		return nil, err
	}
	if cfg.Exec == nil || cfg.Connected == nil {
		return nil, errors.New("remote tools need an exec port and a connection check")
	}
	return &Remote{cfg: cfg, root: root}, nil
}

func (r *Remote) Execute(ctx context.Context, call Call) (string, error) {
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
		return r.bash(ctx, command)
	case editorTool:
		out, err := r.editor(ctx, call.Input)
		if err != nil && ctx.Err() != nil {
			return "", errors.New("cancelled")
		}
		return out, err
	default:
		return "", errors.New("unsupported tool")
	}
}

func (r *Remote) ensureConnected() error {
	if r.cfg.Connected() {
		return nil
	}
	return errors.New("host `" + string(r.cfg.Host) + "` is not connected")
}

func (r *Remote) bash(ctx context.Context, command string) (string, error) {
	if v := killguard.CheckCommand(command); v.Denied {
		return "", errors.New(v.Reason)
	}
	if len(command) > maxCommand {
		return "", errors.New("command is too large")
	}
	if err := r.ensureConnected(); err != nil {
		return "", err
	}
	marker, err := newMarker()
	if err != nil {
		return "", err
	}
	script := hosts.RemotePathPrefix(r.cfg.RemotePath) + bashScript(r.root, command, marker, r.cfg.Limits.OutputBytes)
	runCtx, cancel := context.WithTimeout(ports.WithExecBudget(ctx, r.cfg.Limits.Timeout+sshSlack), r.cfg.Limits.Timeout)
	defer cancel()
	res, err := r.cfg.Exec.Exec(runCtx, r.cfg.Fence, script, nil)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return "", errors.New("cancelled")
		case runCtx.Err() != nil:
			return "", errors.New("command timed out")
		default:
			return "", fmt.Errorf("remote command could not run: %v", err)
		}
	}
	if err := sshExitFailure(r.cfg.Host, res); err != nil {
		return "", err
	}
	body, code, err := parseBashReply(lossyUTF8([]byte(res.Stdout)), marker, r.cfg.Limits.OutputBytes)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("command failed (exit %d): %s", code, body)
	}
	return body, nil
}

func (r *Remote) read(ctx context.Context, rel string) (readReply, error) {
	if err := r.ensureConnected(); err != nil {
		return readReply{}, err
	}
	budget := r.cfg.Limits.Timeout + sshSlack
	runCtx, cancel := context.WithTimeout(ports.WithExecBudget(ctx, budget), budget)
	defer cancel()
	res, err := r.cfg.Exec.Exec(runCtx, r.cfg.Fence, readScript(r.root, rel), nil)
	if err != nil {
		return readReply{}, fmt.Errorf("remote read failed: %v", err)
	}
	if err := sshExitFailure(r.cfg.Host, res); err != nil {
		return readReply{}, err
	}
	return parseReadReply(res.Stdout)
}

func (r *Remote) write(ctx context.Context, script, data string) error {
	if err := r.ensureConnected(); err != nil {
		return err
	}
	budget := r.cfg.Limits.Timeout + sshSlack
	runCtx, cancel := context.WithTimeout(ports.WithExecBudget(ctx, budget), budget)
	defer cancel()
	stdin := []byte(data)
	if stdin == nil {
		stdin = []byte{}
	}
	res, err := r.cfg.Exec.Exec(runCtx, r.cfg.Fence, script, stdin)
	if err != nil {
		return fmt.Errorf("remote write failed: %v", err)
	}
	if err := sshExitFailure(r.cfg.Host, res); err != nil {
		return err
	}
	return parseWriteReply(lossyUTF8([]byte(res.Stdout)))
}

func (r *Remote) editor(ctx context.Context, in map[string]any) (string, error) {
	command, ok := in["command"].(string)
	if !ok {
		return "", errors.New("missing editor command")
	}
	path, ok := in["path"].(string)
	if !ok {
		return "", errors.New("missing path")
	}
	field := func(key string) (string, error) {
		v, ok := in[key].(string)
		if !ok {
			return "", errors.New("missing " + key)
		}
		return v, nil
	}
	switch command {
	case "view", "create", "str_replace", "insert":
	default:
		return "", errors.New("unsupported editor command")
	}
	rel, err := resolvePath(r.root, path)
	if err != nil {
		return "", err
	}
	if command == "create" {
		content, err := field("file_text")
		if err != nil {
			return "", err
		}
		if len(content) > maxFile {
			return "", errors.New("file size limit exceeded")
		}
		if rel == "" {
			return "", errors.New("file path required")
		}
		if err := r.write(ctx, createScript(r.root, rel, len(content)), content); err != nil {
			return "", err
		}
		return "created", nil
	}
	reply, err := r.read(ctx, rel)
	if err != nil {
		return "", err
	}
	_, hasRange := in["view_range"]
	var text string
	switch reply.kind {
	case readMissing:
		return "", errors.New("path cannot be resolved")
	case readDir:
		if command != "view" {
			return "", errors.New("only single-link regular files are editable")
		}
		if hasRange {
			return "", errors.New("view_range requires a file")
		}
		return renderDir(reply.names)
	case readFile:
		text = reply.text
	}
	if command == "view" {
		return renderView(text, in["view_range"], hasRange)
	}
	var updated string
	if command == "str_replace" {
		oldStr, err := field("old_str")
		if err != nil {
			return "", err
		}
		newStr, err := field("new_str")
		if err != nil {
			return "", err
		}
		updated, err = applyStrReplace(text, oldStr, newStr)
		if err != nil {
			return "", err
		}
	} else {
		line, ok := jsonUint(in["insert_line"])
		if !ok {
			return "", errors.New("invalid insert_line")
		}
		newStr, err := field("new_str")
		if err != nil {
			return "", err
		}
		updated, err = applyInsert(text, line, newStr)
		if err != nil {
			return "", err
		}
	}
	if len(updated) > maxFile {
		return "", errors.New("file size limit exceeded")
	}
	if err := r.write(ctx, replaceScript(r.root, rel, len(updated), reply.fp), updated); err != nil {
		return "", err
	}
	return "updated", nil
}

func newMarker() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("marker unavailable: %v", err)
	}
	return "__AM_API_EXIT_" + hex.EncodeToString(b[:]) + "__", nil
}

func sshExitFailure(host ports.HostID, res ports.ExecResult) error {
	if res.ExitCode == 0 {
		return nil
	}
	msg := res.Stderr
	if msg == "" {
		msg = "no stderr"
	}
	return fmt.Errorf("ssh %s failed (exit %d): %s", host, res.ExitCode, msg)
}
