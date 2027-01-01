//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	winbgapi "github.com/Eden-Sun/agents-manager/godaemon/internal/api/winbg"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appdir"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/winbg"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

const stopWait = 90 * time.Second

var startedInBackground = takeBackgroundMarker()

var windowsCommand = runWindowsCommand

func takeBackgroundMarker() bool {
	marked := os.Getenv(winbg.EnvMarker) == "1"
	_ = os.Unsetenv(winbg.EnvMarker)
	return marked
}

func controlInstance(ctx context.Context, dataDir string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	release, err := winbg.Claim(dataDir, startedInBackground, cancel)
	if err != nil {
		slog.Warn("stop and status commands cannot reach this process", "error", err)
		release = func() {}
	}
	if startedInBackground {
		winbg.KeepLogSmall(dataDir)
	}
	winbgapi.Configure(&winbgapi.Host{
		Background: startedInBackground,
		Autostart: func(context.Context) (winbg.Autostart, error) {
			return readAutostart(dataDir)
		},
		SetAutostart: func(_ context.Context, enabled bool) error {
			command, err := autostartCommand(dataDir)
			if err != nil {
				return err
			}
			return winbg.SetAutostart(enabled, command)
		},
		Stop: cancel,
	})
	return ctx, func() {
		if ctx.Err() != nil {
			fmt.Println("Agents Manager 已正常關閉 / Agents Manager shut down cleanly")
		}
		release()
		cancel()
	}
}

func autostartCommand(dataDir string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return winbg.Command(exe, dataDir, appdir.DefaultDir()), nil
}

func readAutostart(dataDir string) (winbg.Autostart, error) {
	command, err := autostartCommand(dataDir)
	if err != nil {
		return winbg.Autostart{}, err
	}
	return winbg.ReadAutostart(command)
}

func printStaleAutostart(w io.Writer, dataDir string) {
	auto, err := readAutostart(dataDir)
	if err != nil || auto.State != winbg.AutostartStale {
		return
	}
	note, noteZh := "", ""
	if !auto.PathExists {
		note, noteZh = " (that file no longer exists)", "（那個檔案已經不在）"
	}
	fmt.Fprintf(w, "隨 Windows 啟動仍指向 %s%s。到「設定 → 環境準備」重新設定。\nStart with Windows still points to %s%s. Set it again in Settings > Setup.\n", auto.Path, noteZh, auto.Path, note)
}

func runWindowsCommand(args []string, stdout, stderr io.Writer) (int, bool) {
	name := args[0]
	if name != "start" && name != "stop" && name != "status" {
		return 0, false
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "data directory (default: AM_DATA_DIR or %APPDATA%\\agents-manager)")
	var atSignIn *bool
	if name == "start" {
		atSignIn = fs.Bool("at-sign-in", false, "return as soon as the background process is created")
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "usage: agents-managerd %s [--data-dir <path>]\n", name)
		return 2, true
	}
	if *dataDir != "" {
		_ = os.Setenv("AM_DATA_DIR", *dataDir)
	}
	cfgPath, err := serveConfigPath("", os.Getenv("AM_DATA_DIR"))
	if err == nil {
		var dir string
		dir, err = filepath.Abs(filepath.Dir(cfgPath))
		if err == nil {
			switch name {
			case "start":
				err = startBackground(stdout, dir, *atSignIn)
			case "stop":
				err = stopInstance(stdout, dir)
			default:
				return instanceStatus(stdout, stderr, dir), true
			}
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1, true
	}
	return 0, true
}

func instanceAddress(dir string) (netip.AddrPort, string, bool) {
	addr, ok := configuredAddress(dir)
	if !ok {
		return addr, "", false
	}
	return addr, "http://" + addr.String(), true
}

func startBackground(stdout io.Writer, dir string, atSignIn bool) error {
	if err := localfs.EnsureDataDir(dir); err != nil {
		return err
	}
	running, background, err := winbg.Running(dir)
	if err != nil {
		return err
	}
	addr, url, hasAddr := instanceAddress(dir)
	if running {
		where, whereZh := "in a console window", "在主控台視窗"
		if background {
			where, whereZh = "in the background", "在背景"
		}
		fmt.Fprintf(stdout, "Agents Manager 已%s執行：%s\nAgents Manager is already running %s: %s\n", whereZh, url, where, url)
		return nil
	}
	if hasAddr {
		switch probe(addr) {
		case occupantOther:
			return fmt.Errorf("%s 已被別的程式使用。\n%s is used by another program.", addr, addr)
		case occupantReady, occupantStarting:
			fmt.Fprintf(stdout, "Agents Manager 已在執行：%s\nAgents Manager is already running: %s\n", url, url)
			return nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	winenv.RefreshPath()
	cmd, err := winbg.Spawn(exe, dir, []string{"serve", "--config", config.PathIn(dir)})
	if err != nil {
		return err
	}
	if atSignIn {
		return cmd.Process.Release()
	}
	exited := make(chan error, 1)
	go func() {
		defer gosafe.Recover("launch.backgroundWait")
		exited <- cmd.Wait()
	}()
	log := filepath.Join(dir, winbg.LogName)
	deadline := time.After(startupWait)
	for {
		running, _, err := winbg.Running(dir)
		if err != nil {
			return err
		}
		if running && (!hasAddr || probe(addr) == occupantReady) {
			fmt.Fprintf(stdout, "Agents Manager 已在背景執行：%s\nAgents Manager is running in the background: %s\nlog: %s\n停止 / to stop: agents-managerd.exe stop\n", url, url, log)
			return nil
		}
		select {
		case <-exited:
			return fmt.Errorf("背景啟動失敗，原因在 %s\nThe background start failed, see %s", log, log)
		case <-deadline:
			return fmt.Errorf("背景程序還沒就緒，請看 %s\nThe background process is not ready yet, see %s", log, log)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func stopInstance(stdout io.Writer, dir string) error {
	stopped, err := winbg.Stop(dir, stopWait)
	if err != nil {
		return err
	}
	if stopped {
		fmt.Fprintln(stdout, "Agents Manager 已停止。Bot 仍在 herdr 裡執行。\nAgents Manager has stopped. Bots keep running in herdr.")
		return nil
	}
	if addr, url, ok := instanceAddress(dir); ok {
		if occ := probe(addr); occ == occupantReady || occ == occupantStarting {
			return fmt.Errorf("%s 有 Agents Manager，但不是用這個資料目錄啟動的（或是舊版），請關掉它的視窗。\nAn Agents Manager answers at %s but was not started from this data directory (or is an older version); close its window.", url, url)
		}
	}
	fmt.Fprintln(stdout, "Agents Manager 沒有在執行。\nAgents Manager is not running.")
	return nil
}

func instanceStatus(stdout, stderr io.Writer, dir string) int {
	running, background, err := winbg.Running(dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_, url, _ := instanceAddress(dir)
	code := 0
	switch {
	case !running:
		fmt.Fprintln(stdout, "not running / 沒有在執行")
		code = 1
	case background:
		fmt.Fprintf(stdout, "running in the background / 在背景執行: %s\n", url)
	default:
		fmt.Fprintf(stdout, "running in a console window / 在主控台視窗執行: %s\n", url)
	}
	auto, err := readAutostart(dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if auto.State != winbg.AutostartStale {
		fmt.Fprintf(stdout, "start with Windows / 隨 Windows 啟動: %s\n", auto.State)
	}
	printStaleAutostart(stdout, dir)
	return code
}
