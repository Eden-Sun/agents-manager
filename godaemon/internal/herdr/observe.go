package herdr

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type ObserveMsg interface {
	observeMsg()
}

type ObserveFrame struct {
	Seq    uint64
	Full   bool
	Width  uint32
	Height uint32
	Bytes  []byte
}

type ObserveClosed struct {
	Reason string
}

func (ObserveFrame) observeMsg()  {}
func (ObserveClosed) observeMsg() {}

type ObserveCmd struct {
	Program string
	Args    []string
	Env     map[string]string
}

func ParseObserveLine(line string) (ObserveMsg, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &fields); err != nil {
		return nil, false
	}
	var typ string
	if !rawString(fields["type"], &typ) {
		return nil, false
	}
	switch typ {
	case "terminal.frame":
		var encoding string
		if raw, has := fields["encoding"]; has && rawString(raw, &encoding) && encoding != "ansi" {
			return nil, false
		}
		var b64 string
		if !rawString(fields["bytes"], &b64) {
			return nil, false
		}
		bytes, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, false
		}
		seq, ok1 := rawUint(fields["seq"])
		full, ok2 := rawBool(fields["full"])
		width, ok3 := rawUint(fields["width"])
		height, ok4 := rawUint(fields["height"])
		if !(ok1 && ok2 && ok3 && ok4) {
			return nil, false
		}
		return ObserveFrame{Seq: seq, Full: full, Width: uint32(width), Height: uint32(height), Bytes: bytes}, true
	case "terminal.closed":
		var reason string
		rawString(fields["reason"], &reason)
		return ObserveClosed{Reason: reason}, true
	}
	return nil, false
}

func rawString(raw json.RawMessage, out *string) bool {
	if len(raw) == 0 || raw[0] != '"' {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}

func rawBool(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 || (raw[0] != 't' && raw[0] != 'f') {
		return false, false
	}
	var v bool
	err := json.Unmarshal(raw, &v)
	return v, err == nil
}

func rawUint(raw json.RawMessage) (uint64, bool) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var n json.Number
	if err := dec.Decode(&n); err != nil {
		return 0, false
	}
	v, err := strconv.ParseUint(n.String(), 10, 64)
	return v, err == nil
}

func ShQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func RemoteScript(pathPrefix, remoteSock, pane string, cols, rows uint32) string {
	return fmt.Sprintf("%sexec env HERDR_SOCKET_PATH=%s herdr terminal session observe %s --cols %d --rows %d",
		pathPrefix, ShQuote(remoteSock), ShQuote(pane), cols, rows)
}

func LocalObserveCmd(program, socket, pane string, cols, rows uint32) ObserveCmd {
	return ObserveCmd{
		Program: program,
		Args:    []string{"terminal", "session", "observe", pane, "--cols", fmt.Sprint(cols), "--rows", fmt.Sprint(rows)},
		Env:     map[string]string{"HERDR_SOCKET_PATH": socket},
	}
}

func RemoteObserveCmd(sshOpts []string, target, script string) ObserveCmd {
	args := append([]string{"-T"}, sshOpts...)
	args = append(args, target, script)
	return ObserveCmd{Program: "ssh", Args: args}
}

type ObserveStream struct {
	cmd *exec.Cmd
	r   *bufio.Reader
}

func StartObserve(c ObserveCmd) (*ObserveStream, error) {
	cmd := exec.Command(c.Program, c.Args...)
	if len(c.Env) > 0 {
		env := os.Environ()
		for k, v := range c.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	cmd.Stdin = nil
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &ObserveStream{cmd: cmd, r: bufio.NewReader(stdout)}, nil
}

func (s *ObserveStream) Next() (ObserveMsg, bool) {
	for {
		line, err := readLine(s.r)
		if msg, ok := ParseObserveLine(line); ok {
			return msg, true
		}
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				slog.Warn("herdr observe stream closed", "error", err)
			}
			return nil, false
		}
	}
}

func (s *ObserveStream) Wait() error {
	return s.cmd.Wait()
}

func (s *ObserveStream) Close() {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.cmd.Wait()
}
