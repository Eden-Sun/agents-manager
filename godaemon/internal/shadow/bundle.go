package shadow

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	InitDBFile    = "init.sqlite3"
	FinalDBFile   = "expected_final.sqlite3"
	TraceFile     = "trace.jsonl"
	HookFile      = "hook.jsonl"
	HTTPFile      = "http.jsonl"
	CurrentFile   = "current"
	BootDirPrefix = "boot-"
)

type Bundle struct {
	Dir             string
	BootName        string
	InitDBPath      string
	ExpectedFinalDB string
	Trace           []TraceEntry
	Hooks           []TraceEntry
	HTTP            []TraceEntry
}

type TraceEntry struct {
	Seq       uint64          `json:"seq"`
	Kind      string          `json:"kind"`
	StartedMS int64           `json:"started_ms,omitempty"`
	TSMs      int64           `json:"ts_ms,omitempty"`
	PID       int             `json:"pid,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

type HTTPEntry struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Query      *string           `json:"query,omitempty"`
	ReqHeaders map[string]string `json:"req_headers,omitempty"`
	ReqBody    json.RawMessage   `json:"req_body,omitempty"`
	Status     int               `json:"status"`
	ResHeaders map[string]string `json:"res_headers,omitempty"`
	ResBody    json.RawMessage   `json:"res_body,omitempty"`
}

type HookEntry struct {
	Provider string          `json:"provider"`
	Event    string          `json:"event"`
	Bot      string          `json:"bot"`
	Stdin    json.RawMessage `json:"stdin,omitempty"`
	Stdout   json.RawMessage `json:"stdout,omitempty"`
	ExitCode int             `json:"exit_code"`
}

type HerdrRPCEntry struct {
	Socket  string          `json:"socket"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
	IsWrite bool            `json:"is_write"`
	OK      bool            `json:"ok"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type HerdrEventEntry struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data,omitempty"`
}

type WSOutEntry struct {
	TraceSeq  uint64          `json:"-"`
	TSMs      int64           `json:"-"`
	Reconcile bool            `json:"-"`
	WSSeq     uint64          `json:"ws_seq"`
	EventKind string          `json:"event_kind"`
	Data      json.RawMessage `json:"data,omitempty"`
}

type SSEOutEntry struct {
	TraceSeq uint64            `json:"-"`
	TSMs     int64             `json:"-"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Lines    []json.RawMessage `json:"lines"`
}

type TranscriptSnapEntry struct {
	What       string `json:"what"`
	PathSHA256 string `json:"path_sha256"`
	FileName   string `json:"file_name"`
	Offset     uint64 `json:"offset"`
	Content    string `json:"content"`
}

func ResolveBootDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("shadow bundle directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve bundle path %q: %w", dir, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("stat bundle path %q: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("bundle path %q is not a directory", abs)
	}
	if fileExists(filepath.Join(abs, InitDBFile)) && fileExists(filepath.Join(abs, TraceFile)) {
		return abs, nil
	}
	curPath := filepath.Join(abs, CurrentFile)
	raw, err := os.ReadFile(curPath)
	if err != nil {
		return "", fmt.Errorf("bundle directory %q has neither %s/%s nor %s: %w", abs, InitDBFile, TraceFile, CurrentFile, err)
	}
	name := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(name, BootDirPrefix) || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid %s pointer %q in %q", CurrentFile, name, abs)
	}
	bootDir := filepath.Join(abs, name)
	bi, err := os.Stat(bootDir)
	if err != nil || !bi.IsDir() {
		return "", fmt.Errorf("boot directory %q referenced by %s does not exist", bootDir, CurrentFile)
	}
	return bootDir, nil
}

func LoadBundle(dir string) (*Bundle, error) {
	bootDir, err := ResolveBootDir(dir)
	if err != nil {
		return nil, err
	}
	initPath := filepath.Join(bootDir, InitDBFile)
	finalPath := filepath.Join(bootDir, FinalDBFile)
	tracePath := filepath.Join(bootDir, TraceFile)
	for _, req := range []string{initPath, finalPath, tracePath} {
		if !fileExists(req) {
			return nil, fmt.Errorf("bundle %q missing required file %s", bootDir, filepath.Base(req))
		}
	}
	traceEntries, err := readJSONL(tracePath, true)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", tracePath, err)
	}
	hookEntries, err := readOptionalJSONL(filepath.Join(bootDir, HookFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", HookFile, err)
	}
	httpEntries, err := readOptionalJSONL(filepath.Join(bootDir, HTTPFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", HTTPFile, err)
	}
	return &Bundle{
		Dir:             bootDir,
		BootName:        filepath.Base(bootDir),
		InitDBPath:      initPath,
		ExpectedFinalDB: finalPath,
		Trace:           traceEntries,
		Hooks:           hookEntries,
		HTTP:            httpEntries,
	}, nil
}

func (e TraceEntry) AsHTTP() (HTTPEntry, error) {
	var out HTTPEntry
	if err := json.Unmarshal(e.Raw, &out); err != nil {
		return out, fmt.Errorf("trace seq %d http: %w", e.Seq, err)
	}
	return out, nil
}

func (e TraceEntry) AsHook() (HookEntry, error) {
	var out HookEntry
	if err := json.Unmarshal(e.Raw, &out); err != nil {
		return out, fmt.Errorf("trace seq %d hook: %w", e.Seq, err)
	}
	return out, nil
}

func (e TraceEntry) AsHerdrRPC() (HerdrRPCEntry, error) {
	var out HerdrRPCEntry
	if err := json.Unmarshal(e.Raw, &out); err != nil {
		return out, fmt.Errorf("trace seq %d herdr rpc: %w", e.Seq, err)
	}
	return out, nil
}

func (e TraceEntry) AsHerdrEvent() (HerdrEventEntry, error) {
	var out HerdrEventEntry
	if err := json.Unmarshal(e.Raw, &out); err != nil {
		return out, fmt.Errorf("trace seq %d herdr event: %w", e.Seq, err)
	}
	return out, nil
}

func (e TraceEntry) AsWSOut() (WSOutEntry, error) {
	var out WSOutEntry
	if err := json.Unmarshal(e.Raw, &out); err != nil {
		return out, fmt.Errorf("trace seq %d ws_out: %w", e.Seq, err)
	}
	out.TraceSeq = e.Seq
	out.TSMs = e.TSMs
	return out, nil
}

func (e TraceEntry) AsTranscriptSnap() (TranscriptSnapEntry, error) {
	var out TranscriptSnapEntry
	if err := json.Unmarshal(e.Raw, &out); err != nil {
		return out, fmt.Errorf("trace seq %d transcript_snap: %w", e.Seq, err)
	}
	return out, nil
}

func (b *Bundle) HerdrReads() ([]HerdrRPCEntry, error) {
	var out []HerdrRPCEntry
	for _, e := range b.Trace {
		if e.Kind != "herdr_read" {
			continue
		}
		rpc, err := e.AsHerdrRPC()
		if err != nil {
			return nil, err
		}
		out = append(out, rpc)
	}
	return out, nil
}

func (b *Bundle) HerdrWriteIntents() ([]HerdrRPCEntry, error) {
	var out []HerdrRPCEntry
	for _, e := range b.Trace {
		if e.Kind != "herdr_write_intent" {
			continue
		}
		rpc, err := e.AsHerdrRPC()
		if err != nil {
			return nil, err
		}
		out = append(out, rpc)
	}
	return out, nil
}

func (b *Bundle) WSOuts() ([]WSOutEntry, error) {
	var out []WSOutEntry
	afterSnapshot := false
	for _, e := range b.Trace {
		if e.Kind != "ws_out" {
			afterSnapshot = false
			if e.Kind == "herdr_read" {
				if rpc, err := e.AsHerdrRPC(); err == nil && rpc.Method == "session.snapshot" {
					afterSnapshot = true
				}
			}
			continue
		}
		ev, err := e.AsWSOut()
		if err != nil {
			return nil, err
		}
		ev.Reconcile = afterSnapshot
		afterSnapshot = false
		out = append(out, ev)
	}
	return out, nil
}

func (b *Bundle) SSEOuts() ([]SSEOutEntry, error) {
	var out []SSEOutEntry
	for _, e := range b.Trace {
		if e.Kind != "sse_out" {
			continue
		}
		var ev SSEOutEntry
		if err := json.Unmarshal(e.Raw, &ev); err != nil {
			return nil, fmt.Errorf("trace seq %d sse_out: %w", e.Seq, err)
		}
		ev.TraceSeq = e.Seq
		ev.TSMs = e.TSMs
		out = append(out, ev)
	}
	return out, nil
}

func readOptionalJSONL(path string) ([]TraceEntry, error) {
	if !fileExists(path) {
		return nil, nil
	}
	return readJSONL(path, false)
}

func readJSONL(path string, strictSeq bool) ([]TraceEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	var entries []TraceEntry
	lineNo := 0
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("line %d: %w", lineNo+1, err)
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			lineNo++
			var entry TraceEntry
			if uErr := json.Unmarshal([]byte(trimmed), &entry); uErr != nil {
				return nil, fmt.Errorf("line %d: invalid JSON: %w", lineNo, uErr)
			}
			entry.Raw = json.RawMessage(trimmed)
			entries = append(entries, entry)
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Seq < entries[j].Seq
	})
	if strictSeq {
		seen := make(map[uint64]struct{}, len(entries))
		for _, e := range entries {
			if e.Seq == 0 {
				return nil, fmt.Errorf("trace entry kind=%q has seq=0", e.Kind)
			}
			if _, dup := seen[e.Seq]; dup {
				return nil, fmt.Errorf("duplicate trace seq %d", e.Seq)
			}
			seen[e.Seq] = struct{}{}
		}
	}
	return entries, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
