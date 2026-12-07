package remotecargo

import (
	"bytes"
	"fmt"
	"strings"
	"time"
)

const (
	probeTimeout   = 90 * time.Second
	installTimeout = 20 * time.Minute
)

const probeSh = `printf 'OS='; uname -s; printf 'ARCH='; uname -m; PATH="$HOME/.cargo/bin:$PATH"; echo "CARGO=$(command -v cargo)"; cargo --version 2>/dev/null || true; echo "CLIPPY=$(cargo clippy --version 2>/dev/null)"`

const installSh = `set -e
PATH="$HOME/.cargo/bin:$PATH"
if command -v cargo >/dev/null 2>&1; then
printf 'ALREADY='; cargo --version
else
if ! command -v curl >/dev/null 2>&1; then echo 'remote host has no curl; install curl (or rustup) there first' >&2; exit 2; fi
curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y --profile minimal --component clippy --no-modify-path
printf 'INSTALLED='; "$HOME/.cargo/bin/cargo" --version
fi
if ! cargo clippy --version >/dev/null 2>&1 && command -v rustup >/dev/null 2>&1; then rustup component add clippy >&2 || true; fi
cargo clippy --version >/dev/null 2>&1 || echo 'CLIPPY_MISSING=1'
command -v cc >/dev/null 2>&1 || command -v gcc >/dev/null 2>&1 || echo 'CC_MISSING=1'
`

type probeResult struct {
	OS, Arch, CargoPath, CargoVersion, ClippyVersion string
}

func (p probeResult) CargoMissing() bool { return p.CargoPath == "" }

func (p probeResult) ClippyMissing() bool { return p.CargoPath != "" && p.ClippyVersion == "" }

func parseProbe(stdout string) probeResult {
	var p probeResult
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "OS="):
			p.OS = strings.TrimPrefix(line, "OS=")
		case strings.HasPrefix(line, "ARCH="):
			p.Arch = strings.TrimPrefix(line, "ARCH=")
		case strings.HasPrefix(line, "CARGO="):
			p.CargoPath = strings.TrimPrefix(line, "CARGO=")
		case strings.HasPrefix(line, "cargo "):
			p.CargoVersion = line
		case strings.HasPrefix(line, "CLIPPY="):
			p.ClippyVersion = strings.TrimPrefix(line, "CLIPPY=")
		}
	}
	return p
}

func runProbe(e execEnv, r remoteCfg) (probeResult, string, error) {
	e.stop = timeoutStop(probeTimeout)
	code, out, errb, err := hostScriptOutput(e, r, probeSh, "probe")
	if err != nil {
		return probeResult{}, "", err
	}
	if code != 0 {
		return probeResult{}, "", fmt.Errorf("ssh probe failed (exit %d): %s", code, strings.TrimSpace(string(errb)))
	}
	return parseProbe(string(out)), string(out), nil
}

type installResult struct {
	AlreadyInstalled bool
	CargoVersion     string
	ClippyMissing    bool
	CCMissing        bool
	Output           string
}

func parseInstall(stdout string) installResult {
	var r installResult
	r.Output = strings.TrimSpace(stdout)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "ALREADY="):
			r.AlreadyInstalled = true
			r.CargoVersion = strings.TrimPrefix(line, "ALREADY=")
		case strings.HasPrefix(line, "INSTALLED="):
			r.CargoVersion = strings.TrimPrefix(line, "INSTALLED=")
		case line == "CLIPPY_MISSING=1":
			r.ClippyMissing = true
		case line == "CC_MISSING=1":
			r.CCMissing = true
		}
	}
	return r
}

func runInstall(e execEnv, r remoteCfg) (installResult, error) {
	e.stop = timeoutStop(installTimeout)
	cmd, err := hostShell(r, e.auth, installSh)
	if err != nil {
		return installResult{}, err
	}
	var out, errb bytes.Buffer
	code, err := runProc(e.starter, cmd, runSpec{stdout: &out, stderr: &errb, stop: e.stop})
	if err != nil {
		return installResult{}, fmt.Errorf("install toolchain: %w", err)
	}
	if code != 0 {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return installResult{}, fmt.Errorf("rustup install failed (exit %d): %s", code, msg)
	}
	return parseInstall(out.String()), nil
}
