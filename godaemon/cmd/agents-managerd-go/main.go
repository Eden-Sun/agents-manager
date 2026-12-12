package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/proxy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webui"
)

const (
	defaultPort     = 7791
	rustPort        = 7788
	defaultUpstream = "http://127.0.0.1:7788"
)

var afterBuild func(*core)

func main() {
	args := os.Args[1:]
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
	upstream := flags.String("upstream", defaultUpstream, "Rust daemon base URL that receives every unregistered route")
	webSource := flags.String("web", webEmbedded, "who serves the front page and static files: embedded or upstream")
	shadowDB := flags.String("shadow-db", "", "absolute path of an isolated shadow copy of the database; builds the go-p3 wiring on it")
	shadowRun := flags.Bool("shadow-run", false, "with --shadow-db: also run startup recovery and background loops against replay ports")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var shadowRequested, explicitPort, explicitDir, explicitUpstream bool
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "data-dir":
			explicitDir = true
		case "upstream":
			explicitUpstream = true
		case "shadow-db":
			shadowRequested = true
		case "port":
			explicitPort = true
		}
	})
	if *live {
		if shadowRequested || *shadowRun || explicitUpstream || *webSource != webEmbedded {
			return errors.New("--live cannot use shadow or upstream options")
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
		if *port == rustPort || *port == defaultPort {
			return fmt.Errorf("--shadow-db cannot use reserved port %d; choose another --port <unused-port>", *port)
		}
		if *shadowDB == "" {
			return errors.New("--shadow-db requires an absolute database path")
		}
	}
	if !*live && *port == rustPort {
		return fmt.Errorf("port %d is reserved for the Rust daemon", rustPort)
	}
	if *port < 1 || *port > 65535 {
		return fmt.Errorf("invalid port %d", *port)
	}
	if *shadowRun && *shadowDB == "" {
		return errors.New("--shadow-run needs --shadow-db")
	}
	if err := checkWebSource(*webSource, *shadowDB); err != nil {
		return err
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
	} else {
		up, err := proxy.NewWithShutdown(*upstream, ctx.Done())
		if err != nil {
			return err
		}
		up = deps.Forwarded(up)
		if err := initAPI(*dataDir, up); err != nil {
			return err
		}
		initEmitter(*upstream, os.Getenv("AM_GATEWAY_SECRET"))
		handler = buildHandler(web, up, ownWeb(*webSource), access.RustState(*upstream, deps.Current().UIToken.Current))
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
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

func buildHandler(web fs.FS, up http.Handler, own func(*http.Request) bool, external func() access.State) http.Handler {
	return deps.MarkServed(access.Guard(access.FromEnv(external, server.ProxyOnly(up)))(server.New(web, up, own)))
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, ".config", "agents-manager")
}
