package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const serveUsage = "usage: agents-managerd serve [--config <path>]"

type exitStatus struct {
	code int
	msg  string
}

func (e *exitStatus) Error() string { return e.msg }

func route(ctx context.Context, args []string, stderr io.Writer) error {
	switch {
	case len(args) == 0:
		return &exitStatus{code: 2, msg: "error: a subcommand is required (serve)\n" + serveUsage}
	case args[0] == "serve":
		return runServe(ctx, args[1:], stderr)
	case strings.HasPrefix(args[0], "-"):
		return serve(ctx, args)
	default:
		return &exitStatus{code: 2, msg: fmt.Sprintf("error: unrecognized subcommand '%s'", args[0])}
	}
}

func runServe(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configArg := fs.String("config", "", "override the config path (default ~/.config/agents-manager/config.toml)")
	devWatch := fs.Bool("dev-watch-all-panes", false, "M1 aid: also subscribe to agent status for every pane already in the session")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return &exitStatus{code: 0, msg: serveUsage}
		}
		return &exitStatus{code: 2, msg: fmt.Sprintf("error: %v\n%s", err, serveUsage)}
	}
	if fs.NArg() > 0 {
		return &exitStatus{code: 2, msg: fmt.Sprintf("error: unexpected argument '%s'\n%s", fs.Arg(0), serveUsage)}
	}
	if *devWatch {
		return &exitStatus{code: 2, msg: "error: --dev-watch-all-panes 尚未在 Go 版實作，請改用 Rust daemon"}
	}
	cfgPath, err := serveConfigPath(*configArg, os.Getenv("AM_DATA_DIR"))
	if err != nil {
		return fatalStatus(err)
	}
	dir := filepath.Dir(cfgPath)
	if err := ensureDataDirPlatform(dir); err != nil {
		return fatalStatus(err)
	}
	err = serve(ctx, []string{"--live", "--data-dir", dir})
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return fatalStatus(fmt.Errorf("資料目錄 %s 已經有一顆 daemon 佔著（%v）。同一個資料目錄只能有一顆 daemon：要隔離測試請把 --config 指到另一個目錄，資料目錄會跟著設定檔走。", dir, err))
	}
	if err != nil {
		return fatalStatus(err)
	}
	return nil
}

func serveConfigPath(configArg, envDir string) (string, error) {
	if configArg == "" {
		if envDir == "" {
			envDir = defaultDataDir()
		}
		return config.PathIn(envDir), nil
	}
	abs, err := filepath.Abs(configArg)
	if err != nil {
		return "", err
	}
	name := filepath.Base(abs)
	if name != filepath.Base(config.PathIn("")) {
		return "", fmt.Errorf("--config %s：Go 版目前只接受檔名 %s", configArg, filepath.Base(config.PathIn("")))
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", fmt.Errorf("--config: %w", err)
	}
	file := filepath.Join(parent, name)
	if _, err := os.Lstat(file); err == nil {
		if _, err := os.Stat(file); err != nil {
			return "", fmt.Errorf("%s 是解析不了的 symlink（%v）：拒絕把它當成設定檔", file, err)
		}
	}
	return file, nil
}

func fatalStatus(err error) error {
	return &exitStatus{code: 1, msg: "fatal: " + err.Error()}
}

func report(w io.Writer, err error) int {
	var st *exitStatus
	if errors.As(err, &st) {
		if st.msg != "" {
			fmt.Fprintln(w, st.msg)
		}
		return st.code
	}
	fmt.Fprintln(w, "agents-managerd-go:", err)
	return 1
}
