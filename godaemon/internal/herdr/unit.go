package herdr

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type UnitStart struct {
	Program string
	args    []string
	Env     map[string]string
}

func instanceNameOK(session string) bool {
	if session == "" || strings.HasPrefix(session, ".") {
		return false
	}
	for i := 0; i < len(session); i++ {
		b := session[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_' || b == '.') {
			return false
		}
	}
	return true
}

func SystemdUnitStart(uid int, hasRuntimeDir bool, session string) *UnitStart {
	if !instanceNameOK(session) {
		return nil
	}
	env := map[string]string{}
	if !hasRuntimeDir {
		env["XDG_RUNTIME_DIR"] = fmt.Sprintf("/run/user/%d", uid)
	}
	return &UnitStart{
		Program: "systemctl",
		args:    []string{"--user", "start", "herdr@" + session + ".service"},
		Env:     env,
	}
}

func UnitStartForThisHost(session string) *UnitStart {
	if runtime.GOOS != "linux" {
		return nil
	}
	_, has := os.LookupEnv("XDG_RUNTIME_DIR")
	return SystemdUnitStart(os.Getuid(), has, session)
}

func (u *UnitStart) Run() error {
	cmd := exec.Command(u.Program, u.args...)
	cmd.Env = os.Environ()
	for k, v := range u.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if _, isExit := err.(*exec.ExitError); !isExit {
			return fmt.Errorf("%s: %w", u.Program, err)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		rc := "None"
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			rc = fmt.Sprintf("Some(%d)", code)
		}
		return fmt.Errorf("%s %s rc=%s", u.Program, strings.Join(u.args, " "), rc)
	}
	return nil
}

func StartServer(session, logDir string, unit *UnitStart, herdr string) (string, error) {
	if unit != nil {
		err := unit.Run()
		if err == nil {
			slog.Info("herdr server handed to systemd user unit", "session", session, "unit", "herdr@"+session+".service")
			return "systemd", nil
		}
		slog.Warn("systemctl --user start herdr@… failed; spawning herdr directly", "session", session, "error", err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return "", err
	}
	log, err := os.OpenFile(filepath.Join(logDir, "herdr-server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer log.Close()
	cmd := exec.Command(herdr, "--session", session, "server")
	cmd.Stdin = nil
	cmd.Stdout = log
	cmd.Stderr = log
	configureDetached(cmd)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { _ = cmd.Wait() }()
	return "spawn", nil
}
