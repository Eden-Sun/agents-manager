package remotecargo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	exitEngineNotEnabled = 2
	exitRunLocally       = 125
)

type options struct {
	config     string
	hasConfig  bool
	dataDir    string
	hasDataDir bool
	cwd        string
	hasCwd     bool
	host       string
	hasHost    bool
	listHosts  bool
	engine     Engine
	cargoArgs  []string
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
		case "--data-dir":
			opts.dataDir, opts.hasDataDir = value, true
		case "--cwd":
			opts.cwd, opts.hasCwd = value, true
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
	return runCommand(opts, stdout, stderr)
}

func runCommand(opts options, stdout, stderr io.Writer) int {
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
	return runCLI(opts, stdout, stderr)
}

func resolveDataDir(configPath, given string, hasGiven bool) (string, error) {
	if hasGiven && given != "" {
		return filepath.Abs(given)
	}
	beside := filepath.Dir(configPath)
	if raw, err := os.ReadFile(configPath); err == nil {
		var doc map[string]any
		if _, derr := toml.Decode(string(raw), &doc); derr == nil {
			if v, ok := navigate(doc, "server", "data_dir"); ok {
				if d, ok := v.(string); ok && strings.TrimSpace(d) != "" {
					d = strings.TrimSpace(d)
					if rest, ok := strings.CutPrefix(d, "~/"); ok {
						d = filepath.Join(os.Getenv("HOME"), rest)
					}
					if !filepath.IsAbs(d) {
						d = filepath.Join(beside, d)
					}
					return filepath.Abs(d)
				}
			}
		}
	}
	return filepath.Abs(beside)
}

func newCallID() string {
	return newLeaseToken()[:26]
}

func runCLI(opts options, stdout, stderr io.Writer) int {
	d := decide(opts.config, opts.cargoArgs, os.Environ(), opts.engine, stderr)
	if d.Local {
		if d.Reason != "" {
			fmt.Fprintf(stderr, "agents-manager: 這次 cargo 不轉外部編譯，改在本機跑：%s\n", d.Reason)
		}
		return exitRunLocally
	}
	hosts, ok := onlyHost(d.Hosts, opts.host, opts.hasHost)
	if !ok {
		fmt.Fprintf(stderr, "agents-manager: 這次 cargo 不轉外部編譯：設定裡沒有建置主機 %s\n", opts.host)
		return exitRunLocally
	}
	dataDir, err := resolveDataDir(opts.config, opts.dataDir, opts.hasDataDir)
	if err != nil {
		fmt.Fprintf(stderr, "agents-manager: 這次 cargo 不轉外部編譯，改在本機跑：從設定檔 %s 推不出資料目錄（%v）\n", opts.config, err)
		return exitRunLocally
	}
	cwd := opts.cwd
	if !opts.hasCwd {
		cwd, err = os.Getwd()
		if err != nil {
			fmt.Fprintf(stderr, "agents-manager: 這次 cargo 不轉外部編譯，改在本機跑：讀不到目前目錄（%v）\n", err)
			return exitRunLocally
		}
	}
	labels := make([]string, len(hosts))
	for i, h := range hosts {
		labels[i] = h.targetLabel()
	}
	first := ""
	if len(opts.cargoArgs) > 0 {
		first = opts.cargoArgs[0]
	}
	fmt.Fprintf(stderr, "agents-manager: remote Cargo → %s (%s)\n", strings.Join(labels, " / "), first)
	installSignalHandlers()
	starter := osStarter{}
	e := offloadEnv{
		host: hostEnv{
			starter:      starter,
			dataDir:      dataDir,
			stderr:       stderr,
			auth:         func(r remoteCfg) (sshAuth, error) { return authFor(starter, r, dataDir) },
			describe:     func(r remoteCfg) string { return describeAuth(r, dataDir) },
			checkMaxLoad: os.Getenv("CHECK_MAX_LOAD"),
		},
		rsync:          "rsync",
		pause:          syncRetryPause,
		stdout:         stdout,
		stderr:         stderr,
		testThreadsEnv: os.Getenv("RUST_TEST_THREADS"),
		bot:            os.Getenv("AM_BOT_ID"),
	}
	ctl := newDeadline(uint64(hosts[0].TimeoutSecs)).watchingSignals()
	return runOffload(e, hosts, cwd, opts.cargoArgs, ctl, newCallID(), opts.engine)
}
