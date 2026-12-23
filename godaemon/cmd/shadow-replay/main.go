package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/aiapi"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildslots"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c1"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c2"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c4"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c6"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostcrud"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/ledger"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/misc"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscreads"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscwrites"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/outbox"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/prefs"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projects"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/readmarks"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/releasetriage"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/share"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("shadow-replay", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var bundleDir string
	var liveDataDir string
	var p2Groups string
	var jsonOut string
	var redactContent bool
	var strictTimestamps bool
	var normalizeULIDs bool
	var gate1MaxDiff float64
	var strict bool
	var ignoreDB multiFlag
	var ignoreDBTables multiFlag
	var ignoreWS multiFlag
	var writeTSFields multiFlag

	fs.StringVar(&bundleDir, "bundle", "", "path to Trace Bundle v2 boot directory or record_dir with current pointer")
	fs.StringVar(&liveDataDir, "live-data-dir", "", "optional live data directory path enforced by db.OpenShadowRW")
	fs.StringVar(&p2Groups, "p2-groups", shadow.DefaultP2Groups, "comma-separated P2 route groups enabled for HTTP replay")
	fs.StringVar(&jsonOut, "json-out", "", "optional file path for JSON diff report")
	fs.BoolVar(&redactContent, "redact-content", true, "apply content redaction rules matching golden_record")
	fs.BoolVar(&strictTimestamps, "strict-timestamps", false, "disable per-request write-timestamp window matching")
	fs.BoolVar(&normalizeULIDs, "normalize-new-ulids", true, "align newly created ULID primary keys 1:1 and list them in transparency report")
	fs.Float64Var(&gate1MaxDiff, "gate1-max-diff", shadow.DefaultGate1Threshold, "maximum allowed diff_rate for Gate 1")
	fs.BoolVar(&strict, "strict", false, "exit non-zero on any diff instead of only Gate 1 failure")
	fs.Var(&ignoreDB, "ignore-db", "DB column to ignore ('table.column' or 'column', repeatable or comma-separated)")
	fs.Var(&ignoreDBTables, "ignore-db-table", "DB table to ignore (repeatable or comma-separated)")
	fs.Var(&ignoreWS, "ignore-ws", "WS payload field to ignore (repeatable or comma-separated)")
	fs.Var(&writeTSFields, "write-ts-field", "override default write-timestamp whitelist (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if strings.TrimSpace(bundleDir) == "" {
		fmt.Fprintln(stderr, "usage: shadow-replay --bundle <boot-dir|record-dir> [--live-data-dir <dir>] [--p2-groups csv] [--ignore-db table.col] [--ignore-db-table tbl] [--ignore-ws field] [--write-ts-field scope.field] [--strict-timestamps=false] [--redact-content=true] [--normalize-new-ulids=true] [--gate1-max-diff 0.05] [--strict] [--json-out file]")
		return 2
	}

	driver := shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{P2Groups: p2Groups})
	rep, err := shadow.Run(ctx, shadow.RunOptions{
		BundleDir:               bundleDir,
		LiveDataDir:             liveDataDir,
		Driver:                  driver,
		IgnoreDBColumns:         ignoreDB,
		IgnoreDBTables:          ignoreDBTables,
		IgnoreWSFields:          ignoreWS,
		RedactContent:           redactContent,
		WriteTimestampWhitelist: writeTSFields,
		DisableTimestampWindows: strictTimestamps,
		NormalizeNewULIDs:       &normalizeULIDs,
		Gate1Threshold:          gate1MaxDiff,
	})
	if err != nil {
		fmt.Fprintf(stderr, "shadow-replay error: %v\n", err)
		return 2
	}

	fmt.Fprint(stderr, shadow.FormatSummary(rep))

	encoded, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "marshal report: %v\n", err)
		return 2
	}
	encoded = append(encoded, '\n')

	if jsonOut != "" {
		if err := os.WriteFile(jsonOut, encoded, 0o600); err != nil {
			fmt.Fprintf(stderr, "write json-out: %v\n", err)
			return 2
		}
	} else {
		_, _ = stdout.Write(encoded)
	}

	if strict && !rep.ZeroDiff {
		return 1
	}
	if !rep.Gate1Passed {
		return 1
	}
	return 0
}
