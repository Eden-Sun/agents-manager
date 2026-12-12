package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func canceledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func wantExit(t *testing.T, err error, code int, msgPart string) {
	t.Helper()
	var st *exitStatus
	if !errors.As(err, &st) {
		t.Fatalf("want exit %d containing %q, got %v", code, msgPart, err)
	}
	if st.code != code || !strings.Contains(st.msg, msgPart) {
		t.Fatalf("want exit %d containing %q, got exit %d: %q", code, msgPart, st.code, st.msg)
	}
}

func TestServeBareInvocationIsAUsageError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	wantExit(t, route(canceledCtx(), nil, io.Discard), 2, "serve")
}

func TestServeRejectsShadowAndExtraArguments(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_DATA_DIR", "")
	cases := []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"serve", "--shadow-db", "/tmp/shadow.sqlite3"}, 2, "shadow-db"},
		{[]string{"serve", "--shadow-run"}, 2, "shadow-run"},
		{[]string{"serve", "--upstream", "http://127.0.0.1:7788"}, 2, "upstream"},
		{[]string{"serve", "extra"}, 2, "extra"},
		{[]string{"serve", "--dev-watch-all-panes"}, 2, "dev-watch-all-panes"},
		{[]string{"serve", "--help"}, 0, "usage"},
		{[]string{"stray"}, 2, "stray"},
	}
	for _, c := range cases {
		wantExit(t, route(canceledCtx(), c.args, io.Discard), c.code, c.msg)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "agents-manager")); !os.IsNotExist(err) {
		t.Fatal("touched the default data directory while refusing arguments")
	}
}

func TestServeLockedDirectoryRefusesBeforeWriting(t *testing.T) {
	opts := liveFixture(t)
	lock, err := os.OpenFile(filepath.Join(opts.dataDir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	err = route(canceledCtx(), []string{"serve", "--config", config.PathIn(opts.dataDir)}, io.Discard)
	wantExit(t, err, 1, "已經有一顆 daemon 佔著")
	if _, err := os.Stat(filepath.Join(opts.dataDir, "ui-token")); !os.IsNotExist(err) {
		t.Fatal("wrote ui-token into a locked data directory")
	}
}

func TestServeUsesTheDirectoryBesideTheConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_DATA_DIR", "")
	iso := filepath.Join(t.TempDir(), "iso")
	if err := os.MkdirAll(iso, 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if err := os.WriteFile(config.PathIn(iso), []byte(fmt.Sprintf("[server]\nlisten='127.0.0.1:%d'\n", port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseRouteRuntimes)
	if err := route(canceledCtx(), []string{"serve", "--config", config.PathIn(iso)}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(iso, "daemon.lock")); err != nil {
		t.Fatal("daemon.lock not in the directory beside --config:", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "agents-manager", "ui-token")); !os.IsNotExist(err) {
		t.Fatal("serve --config opened the default data directory")
	}
}

func TestServeConfigPathRules(t *testing.T) {
	dir := t.TempDir()
	if got, err := serveConfigPath("", dir); err != nil || got != filepath.Join(dir, "config.toml") {
		t.Fatalf("default: %q %v", got, err)
	}
	if _, err := serveConfigPath(filepath.Join(dir, "other.toml"), ""); err == nil {
		t.Fatal("accepted a config file name the Go loader cannot read")
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(filepath.Join(dir, "missing-target.toml"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := serveConfigPath(link, ""); err == nil {
		t.Fatal("accepted a dangling config symlink")
	}
}
