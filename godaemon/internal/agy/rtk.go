package agy

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EnableFile     = "agy-rtk"
	RewriteTimeout = 2 * time.Second
	maxCommand     = 64 * 1024
)

func RtkPathFrom(dataDir string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(dataDir, EnableFile))
	if err != nil {
		return "", false
	}
	p := strings.TrimSpace(string(b))
	if !filepath.IsAbs(p) {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return p, true
}

func ShellCommand(payload map[string]any) (string, bool) {
	call, ok := payload["toolCall"].(map[string]any)
	if !ok {
		call, ok = payload["tool_call"].(map[string]any)
		if !ok {
			return "", false
		}
	}
	if name, _ := call["name"].(string); name != "run_command" {
		return "", false
	}
	args, ok := call["args"].(map[string]any)
	if !ok {
		return "", false
	}
	command, ok := args["CommandLine"].(string)
	if !ok || strings.TrimSpace(command) == "" || len(command) > maxCommand {
		return "", false
	}
	return command, true
}

func RunRtkRewrite(rtk, command string, timeout time.Duration) (string, bool) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", false
	}
	cmd := exec.Command(rtk, "rewrite", command)
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return "", false
	}
	w.Close()
	outCh := make(chan []byte, 1)
	go func() {
		defer r.Close()
		buf, _ := io.ReadAll(io.LimitReader(r, maxCommand+1))
		outCh <- buf
	}()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-waitCh:
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-waitCh
		return "", false
	}
	buf := <-outCh
	if !utf8.Valid(buf) {
		return "", false
	}
	out := strings.TrimRight(string(buf), "\r\n")
	if strings.TrimSpace(out) == "" || len(out) > maxCommand {
		return "", false
	}
	return out, true
}

func Decision(command, rewritten string) (string, bool) {
	if rewritten == command {
		return "", false
	}
	return encodeJSON(map[string]any{"decision": "allow", "overwrite": map[string]any{"CommandLine": rewritten}}), true
}

func RewriteDecision(payload map[string]any, rewrite func(string) (string, bool)) (string, bool) {
	command, ok := ShellCommand(payload)
	if !ok {
		return "", false
	}
	rewritten, ok := rewrite(command)
	if !ok {
		return "", false
	}
	return Decision(command, rewritten)
}

func PreToolUseDecision(dataDir, stdinText string) (string, bool) {
	return preToolUseDecisionWith(dataDir, stdinText, RewriteTimeout)
}

func preToolUseDecisionWith(dataDir, stdinText string, timeout time.Duration) (string, bool) {
	rtk, ok := RtkPathFrom(dataDir)
	if !ok {
		return "", false
	}
	var payload map[string]any
	dec := json.NewDecoder(strings.NewReader(strings.TrimLeft(stdinText, string(rune(0xFEFF)))))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil || payload == nil {
		return "", false
	}
	return RewriteDecision(payload, func(c string) (string, bool) { return RunRtkRewrite(rtk, c, timeout) })
}

func encodeJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n")
}
