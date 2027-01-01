//go:build windows

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"golang.org/x/sys/windows"
)

var doubleClick = runDoubleClick

const startupWait = 120 * time.Second

func runDoubleClick() int {
	if !noArguments(os.Args) {
		return 2
	}
	enableColors()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := launch(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "\nAgents Manager 無法啟動 / Agents Manager could not start\n\n%v\n", err)
		fmt.Fprint(os.Stdout, "按 Enter 關閉視窗 / Press Enter to close this window ")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return 1
	}
	return 0
}

func configuredAddress(dir string) (netip.AddrPort, bool) {
	cfg, err := config.Load(dir)
	if err != nil {
		return extaccess.ManagementAddress(formalPort), true
	}
	_, portStr, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return netip.AddrPort{}, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return netip.AddrPort{}, false
	}
	return extaccess.ManagementAddress(uint16(port)), true
}

func launch(ctx context.Context) error {
	cfgPath, err := serveConfigPath("", os.Getenv("AM_DATA_DIR"))
	if err != nil {
		return err
	}
	addr, ok := configuredAddress(filepath.Dir(cfgPath))
	if !ok {
		return serveWithRecover(ctx)
	}
	url := "http://" + addr.String()
	switch probe(addr) {
	case occupantOther:
		return fmt.Errorf("%s 已被別的程式使用。請關掉那個程式，或在 %s 的 [server] listen 換一個 port。\n%s is used by another program. Close it, or change the port in [server] listen in %s.", addr, cfgPath, addr, cfgPath)
	case occupantReady, occupantStarting:
		if !waitUntilReady(addr) {
			return fmt.Errorf("Agents Manager 已在執行，但 %s 沒有就緒。\nAgents Manager is already running, but %s is not ready.", url, url)
		}
		alreadyRunning(url)
		return nil
	}
	fmt.Println("Agents Manager 啟動中… / Agents Manager is starting…")
	var opened atomic.Bool
	go func() {
		defer gosafe.Recover("launch.browserWatch")
		if waitUntilReady(addr) && !opened.Swap(true) {
			fmt.Printf("\nAgents Manager 網址：%s（關閉這個視窗就會停止 Agents Manager）\nAgents Manager is at %s (closing this window stops Agents Manager)\n\n", url, url)
			fmt.Print("不想留著這個視窗：按 Ctrl-C，再在這個資料夾的 PowerShell 執行 .\\agents-managerd.exe start。「設定 → 環境準備」可開啟隨 Windows 啟動。\nTo keep it running without this window: press Ctrl-C, then run .\\agents-managerd.exe start in PowerShell in this folder. Start with Windows is under Settings > Setup.\n\n")
			printStaleAutostart(os.Stdout, filepath.Dir(cfgPath))
			openBrowser(url)
		}
	}()
	err = serveWithRecover(ctx)
	if err == nil {
		return nil
	}
	if occ := probe(addr); occ == occupantReady || occ == occupantStarting {
		if waitUntilReady(addr) {
			if !opened.Swap(true) {
				alreadyRunning(url)
			}
			return nil
		}
	}
	return err
}

func serveWithRecover(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "panic: %v\n%s\n", r, debug.Stack())
			err = errors.New("internal error, see above")
		}
	}()
	return runServe(ctx, nil, os.Stderr)
}

func probe(addr netip.AddrPort) occupantKind {
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.Dial("tcp", addr.String())
	if err != nil {
		return occupantNobody
	}
	_ = conn.Close()
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Get("http://" + addr.String() + "/api/healthz")
	if err != nil {
		return occupantOther
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return occupantOther
	}
	return occupant(resp.StatusCode, string(body))
}

func waitUntilReady(addr netip.AddrPort) bool {
	deadline := time.Now().Add(startupWait)
	for time.Now().Before(deadline) {
		if probe(addr) == occupantReady {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

func alreadyRunning(url string) {
	fmt.Printf("Agents Manager 已在執行：%s\nAgents Manager is already running: %s\n", url, url)
	openBrowser(url)
}

func openBrowser(url string) {
	if _, present := os.LookupEnv("AM_NO_BROWSER"); present {
		return
	}
	if err := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url).Start(); err != nil {
		fmt.Printf("無法自動開啟瀏覽器，請自行開啟 %s / Could not open a browser, please open %s yourself (%v)\n", url, url, err)
	}
}

func enableColors() {
	handle, err := windows.GetStdHandle(uint32(windows.STD_OUTPUT_HANDLE))
	if err != nil {
		return
	}
	var mode uint32
	if err := windows.GetConsoleMode(handle, &mode); err == nil {
		_ = windows.SetConsoleMode(handle, mode|0x0004)
	}
}
