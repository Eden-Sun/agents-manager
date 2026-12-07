package remotecargo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	exitEngineNotEnabled = 2
	exitRunLocally       = 125
)

type options struct {
	config    string
	hasConfig bool
	host      string
	hasHost   bool
	listHosts bool
	engine    Engine
	cargoArgs []string
}

func parseArgs(args []string) (options, error) {
	opts := options{}
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		if a == "--list-hosts" {
			opts.listHosts = true
			i++
			continue
		}
		if !strings.HasPrefix(a, "--") {
			return opts, fmt.Errorf("unexpected argument '%s' found", a)
		}
		name, value, hasEq := strings.Cut(a, "=")
		switch name {
		case "--config", "--data-dir", "--cwd", "--host", "--engine":
		default:
			return opts, fmt.Errorf("unexpected argument '%s' found", name)
		}
		i++
		if !hasEq {
			if i >= len(args) {
				return opts, fmt.Errorf("a value is required for '%s <VALUE>' but none was supplied", name)
			}
			value = args[i]
			i++
		}
		switch name {
		case "--config":
			opts.config, opts.hasConfig = value, true
		case "--host":
			opts.host, opts.hasHost = value, true
		case "--engine":
			e, ok := parseEngine(value)
			if !ok {
				return opts, fmt.Errorf("invalid value '%s' for '--engine <ENGINE>'", value)
			}
			opts.engine = e
		}
	}
	opts.cargoArgs = append([]string(nil), args[i:]...)
	if !opts.hasConfig {
		return opts, errors.New("the following required arguments were not provided:\n  --config <CONFIG>")
	}
	return opts, nil
}

func Run(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	return runCommand(opts, os.Environ(), stdout, stderr)
}

func runCommand(opts options, env []string, stdout, stderr io.Writer) int {
	argv := opts.cargoArgs
	if opts.listHosts {
		argv = nil
	}
	if msg, ok := ensureEngineEnabled(opts.engine, argv); !ok {
		fmt.Fprintf(stderr, "agents-manager: %s\n", msg)
		return exitEngineNotEnabled
	}
	if opts.listHosts {
		return listHosts(opts.config, stdout, stderr)
	}
	return runCLI(opts, env, stderr)
}

func runCLI(opts options, env []string, stderr io.Writer) int {
	d := decide(opts.config, opts.cargoArgs, env, opts.engine, stderr)
	if d.Local {
		if d.Reason != "" {
			fmt.Fprintf(stderr, "agents-manager: 這次 cargo 不轉外部編譯，改在本機跑：%s\n", d.Reason)
		}
		return exitRunLocally
	}
	if _, ok := onlyHost(d.Hosts, opts.host, opts.hasHost); !ok {
		fmt.Fprintf(stderr, "agents-manager: 這次 cargo 不轉外部編譯：設定裡沒有建置主機 %s\n", opts.host)
		return exitRunLocally
	}
	fmt.Fprintln(stderr, "agents-manager: 這次 cargo 不轉外部編譯，改在本機跑：Go 版尚未移植遠端執行（go-p1 B3 未完成，請用 Rust 版）")
	return exitRunLocally
}
