package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func main() {
	var dbPath string
	var jsonOut string

	flag.StringVar(&dbPath, "db", "", "path to SQLite database (opened strictly read-only)")
	flag.StringVar(&jsonOut, "json-out", "", "optional file path for JSON report")
	flag.Parse()

	if dbPath == "" {
		fmt.Fprintln(os.Stderr, "usage: quota-backtest --db <sqlite3-path> [--json-out <file>]")
		os.Exit(2)
	}

	conn, err := db.OpenReadOnlyPath(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "quota-backtest open: %v\n", err)
		os.Exit(2)
	}
	defer conn.Close()

	rep, err := runBacktest(context.Background(), conn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "quota-backtest error: %v\n", err)
		os.Exit(2)
	}

	fmt.Print(formatReport(rep))

	if jsonOut != "" {
		encoded, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "marshal report: %v\n", err)
			os.Exit(2)
		}
		encoded = append(encoded, '\n')
		if err := os.WriteFile(jsonOut, encoded, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write json-out: %v\n", err)
			os.Exit(2)
		}
	}
}
