package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func openReadOnlyDB(dbPath string) (*sql.DB, func(), error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, nil, err
	}
	st, err := os.Stat(absPath)
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		conn, err := db.Open(absPath)
		return conn, func() {}, err
	}
	if filepath.Base(absPath) == db.FileName {
		conn, err := db.Open(filepath.Dir(absPath))
		return conn, func() {}, err
	}
	tmpDir, err := os.MkdirTemp("", "quota-backtest-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	if err := os.Symlink(absPath, filepath.Join(tmpDir, db.FileName)); err != nil {
		cleanup()
		return nil, nil, err
	}
	for _, suf := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(absPath + suf); err == nil {
			_ = os.Symlink(absPath+suf, filepath.Join(tmpDir, db.FileName+suf))
		}
	}
	conn, err := db.Open(tmpDir)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return conn, cleanup, nil
}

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

	conn, cleanup, err := openReadOnlyDB(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "quota-backtest open: %v\n", err)
		os.Exit(2)
	}
	defer func() {
		_ = conn.Close()
		cleanup()
	}()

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
