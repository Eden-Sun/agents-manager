package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appdir"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpsrv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webui"
)

const (
	defaultPort = 7791
	formalPort  = 7788
)

var afterBuild func(*core)

func main() {
	args := os.Args[1:]
	if len(args) == 0 && doubleClick != nil {
		os.Exit(bareStart(os.Getenv("AM_BOT_ID"), os.Stderr, doubleClick))
	}
	if versionRequested(args) {
		printVersion(os.Stdout)
		return
	}
	if code, ok := dispatch(args, os.Stdin, os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	if err := run(args); err != nil {
		os.Exit(report(os.Stderr, err))
	}
}

func bareStart(botID string, stderr io.Writer, start func() int) int {
	if botID != "" {
		fmt.Fprintln(stderr, "agents-managerd without arguments does not start inside a bot pane")
		return 2
	}
	return start()
}

func dispatch(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	if len(args) == 0 {
		return 0, false
	}
	if code, ok := builtinCommand(args, stdout, stderr); ok {
		return code, true
	}
	sub, ok := cli.Lookup(args[0])
	if !ok {
		return 0, false
	}
	return sub(args[1:], stdin, stdout, stderr), true
}

func run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return route(ctx, args, os.Stderr)
}

func serve(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("agents-managerd-go", flag.ContinueOnError)
	live := flags.Bool("live", false, "run the standalone daemon on an existing database")
	port := flags.Int("port", defaultPort, "listen port on 127.0.0.1 (7788 requires --live)")
	dataDir := flags.String("data-dir", defaultDataDir(), "directory holding config.toml")
	shadowDB := flags.String("shadow-db", "", "absolute path of an isolated shadow copy of the database; serves the API from that copy")
	shadowRun := flags.Bool("shadow-run", false, "with --shadow-db: also run startup recovery and background loops against replay ports")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var shadowRequested, explicitPort, explicitDir bool
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "data-dir":
			explicitDir = true
		case "shadow-db":
			shadowRequested = true
		case "port":
			explicitPort = true
		}
	})
	if *live {
		if shadowRequested || *shadowRun {
			return errors.New("--live cannot use shadow options")
		}
		if !explicitDir && os.Getenv("AM_DATA_DIR") != "" {
			*dataDir = os.Getenv("AM_DATA_DIR")
		}
		if !explicitPort {
			p, err := livePort(*dataDir)
			if err != nil {
				return err
			}
			*port = p
		}
	}
	if shadowRequested {
		if !explicitPort {
			return errors.New("--shadow-db requires an explicit --port <unused-port>")
		}
		if *port == formalPort || *port == defaultPort {
			return fmt.Errorf("--shadow-db cannot use reserved port %d; choose another --port <unused-port>", *port)
		}
		if *shadowDB == "" {
			return errors.New("--shadow-db requires an absolute database path")
		}
	}
	if !*live && !shadowRequested {
		return errors.New("needs --live or --shadow-db")
	}
	if *port < 1 || *port > 65535 {
		return fmt.Errorf("invalid port %d", *port)
	}
	if *shadowRun && *shadowDB == "" {
		return errors.New("--shadow-run needs --shadow-db")
	}
	web, err := webui.FS()
	if err != nil {
		return err
	}
	var handler http.Handler
	var wired *core
	if *live {
		exe, errExe := os.Executable()
		if errExe != nil {
			return errExe
		}
		wired, err = buildCore(options{live: true, dataDir: *dataDir, mode: ports.ModeLive, serveAPI: true, port: uint16(*port), exe: exe})
		if err != nil {
			return err
		}
		if afterBuild != nil {
			afterBuild(wired)
		}
		handler = wired.liveHandler(web)
	} else if *shadowDB != "" {
		exe, _ := os.Executable()
		wired, err = buildCore(options{dataDir: *dataDir, shadowDB: *shadowDB, shadowRun: *shadowRun, serveAPI: true, mode: ports.ModeReplay, port: uint16(*port), exe: exe})
		if err != nil {
			return err
		}
		if afterBuild != nil {
			afterBuild(wired)
		}
		handler = shadowHandler(web, wired.state.Startup.IsReady)
	}

	srv := httpsrv.New(handler)
	srv.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(*port))
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		if wired != nil {
			wired.shutdown(nil)
		}
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	if wired != nil {
		if err := wired.start(ctx); err != nil && ctx.Err() == nil {
			wired.shutdown(srv)
			<-errCh
			return err
		}
		if *live {
			herdrErr := wired.bringUpLocalHerdr(ctx)
			wired.syncLocalHerdrAfterBringUp(ctx, herdrErr)
			printWinenvReport(herdrErr)
		}
	}
	select {
	case err := <-errCh:
		if wired != nil {
			wired.shutdown(nil)
		}
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		if wired != nil {
			wired.shutdown(srv)
			<-errCh
			return nil
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func defaultDataDir() string {
	return appdir.DefaultDir()
}
