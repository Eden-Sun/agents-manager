package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	exitPass  = 0
	exitFail  = 1
	exitUsage = 2

	maxSamples    = 50
	maxTokenBytes = 4096
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cutover-diff", flag.ContinueOnError)
	flags.SetOutput(stderr)
	rustURL := flags.String("rust", "", "Rust daemon base URL, loopback only (http://127.0.0.1:<port>)")
	goURL := flags.String("go", "", "Go daemon base URL, loopback only")
	dataDir := flags.String("data-dir", "", "data directory holding ui-token")
	routeList := flags.String("routes", "", "comma-separated route patterns or batches (1A, 1B, 1C); default is all 25")
	jsonOut := flags.String("json-out", "", "write the JSON report to this file (mode 0600)")
	samples := flags.Int("samples", 5, "real ids compared per route")
	timeout := flags.Duration("timeout", 30*time.Second, "limit for one request")
	maxDuration := flags.Duration("max-duration", 15*time.Minute, "limit for the whole run")
	skipServedBy := flags.Bool("test-skip-served-by", false, "isolated tests only: do not require X-AM-Served-By; refused with port 7788")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitPass
		}
		return exitUsage
	}
	usage := func(message string) int {
		fmt.Fprintln(stderr, "cutover-diff:", message)
		return exitUsage
	}
	if flags.NArg() > 0 {
		return usage("unexpected positional arguments")
	}
	if *samples < 1 || *samples > maxSamples {
		return usage(fmt.Sprintf("--samples must be 1 to %d", maxSamples))
	}
	if *timeout <= 0 || *maxDuration <= 0 {
		return usage("--timeout and --max-duration must be positive")
	}
	rust, err := parseBase(*rustURL)
	if err != nil {
		return usage("--rust " + err.Error())
	}
	goBase, err := parseBase(*goURL)
	if err != nil {
		return usage("--go " + err.Error())
	}
	if rust.port == goBase.port {
		return usage("--rust and --go must be different ports")
	}
	if *skipServedBy && (rust.port == productionPort || goBase.port == productionPort) {
		return usage("--test-skip-served-by is refused with port " + productionPort)
	}
	selected, err := selectRoutes(*routeList)
	if err != nil {
		return usage("--routes " + err.Error())
	}
	if *dataDir == "" {
		return usage("--data-dir is required")
	}
	token, err := readToken(*dataDir)
	if err != nil {
		return usage(err.Error())
	}
	var out *reportFile
	if *jsonOut != "" {
		if out, err = createReportFile(*jsonOut); err != nil {
			return usage("--json-out: " + fileProblem(err))
		}
		defer out.discard()
	}

	ctx, cancel := context.WithTimeout(ctx, *maxDuration)
	defer cancel()
	d := newDiffer(newClient(rust, token, *timeout), newClient(goBase, token, *timeout), *samples)
	d.skipServedBy = *skipServedBy
	rep := d.run(ctx, selected)
	rep.writeText(stdout)
	if out != nil {
		if err := out.commit(rep); err != nil {
			fmt.Fprintln(stderr, "cutover-diff: --json-out:", fileProblem(err))
			return exitUsage
		}
	}
	if !rep.Passed {
		return exitFail
	}
	return exitPass
}

func readToken(dataDir string) (string, error) {
	f, err := os.Open(filepath.Join(dataDir, "ui-token"))
	if err != nil {
		return "", errors.New("ui-token in --data-dir: " + fileProblem(err))
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
	if err != nil {
		return "", errors.New("ui-token in --data-dir: " + fileProblem(err))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || len(raw) > maxTokenBytes || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", errors.New("ui-token in --data-dir is empty or malformed")
	}
	return token, nil
}

func fileProblem(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	}
	return "file error"
}

type reportFile struct {
	tmp  *os.File
	path string
}

func createReportFile(path string) (*reportFile, error) {
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cutover-diff-*")
	if err != nil {
		return nil, err
	}
	return &reportFile{tmp: tmp, path: path}, nil
}

func (f *reportFile) commit(rep *report) error {
	enc := json.NewEncoder(f.tmp)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := errors.Join(enc.Encode(rep), f.tmp.Chmod(0o600), f.tmp.Close()); err != nil {
		return err
	}
	return os.Rename(f.tmp.Name(), f.path)
}

func (f *reportFile) discard() {
	_ = f.tmp.Close()
	_ = os.Remove(f.tmp.Name())
}
