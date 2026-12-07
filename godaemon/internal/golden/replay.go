package golden

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

type Options struct {
	InputPath     string
	BaseURL       string
	Headers       http.Header
	IgnoreFields  []string
	Methods       []string
	RedactContent bool
	Client        *http.Client
}

type Diff struct {
	Path     string `json:"path"`
	Expected any    `json:"expected"`
	Actual   any    `json:"actual"`
}

type EntryResult struct {
	Seq            uint64 `json:"seq"`
	Method         string `json:"method"`
	Path           string `json:"path"`
	ExpectedStatus int    `json:"expected_status"`
	ActualStatus   int    `json:"actual_status"`
	Passed         bool   `json:"passed"`
	Skipped        bool   `json:"skipped,omitempty"`
	SkipReason     string `json:"skip_reason,omitempty"`
	Error          string `json:"error,omitempty"`
	Diffs          []Diff `json:"diffs,omitempty"`
}

type Report struct {
	Input    string        `json:"input"`
	BaseURL  string        `json:"base_url"`
	Total    int           `json:"total"`
	Passed   int           `json:"passed"`
	Failed   int           `json:"failed"`
	Skipped  int           `json:"skipped"`
	DiffRate float64       `json:"diff_rate"`
	Entries  []EntryResult `json:"entries"`
}

func ReadRecords(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		var rec Record
		if err := dec.Decode(&rec); err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func Replay(ctx context.Context, opts Options) (*Report, error) {
	records, err := ReadRecords(opts.InputPath)
	if err != nil {
		return nil, err
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	base := strings.TrimRight(opts.BaseURL, "/")
	methodAllow := make(map[string]bool, len(opts.Methods))
	for _, m := range opts.Methods {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m != "" {
			methodAllow[m] = true
		}
	}
	ignore := makeIgnoreSet(opts.IgnoreFields)

	rep := &Report{
		Input:   opts.InputPath,
		BaseURL: base,
		Entries: make([]EntryResult, 0, len(records)),
	}

	for _, rec := range records {
		if rec.Kind != "http" {
			continue
		}
		if len(methodAllow) > 0 && !methodAllow[strings.ToUpper(rec.Method)] {
			rep.Skipped++
			rep.Entries = append(rep.Entries, EntryResult{
				Seq:            rec.Seq,
				Method:         rec.Method,
				Path:           rec.Path,
				ExpectedStatus: rec.Status,
				Skipped:        true,
				SkipReason:     "method_filtered",
			})
			continue
		}
		if isOmittedBody(rec.ResBody) {
			rep.Skipped++
			rep.Entries = append(rep.Entries, EntryResult{
				Seq:            rec.Seq,
				Method:         rec.Method,
				Path:           rec.Path,
				ExpectedStatus: rec.Status,
				Skipped:        true,
				SkipReason:     "omitted_response",
			})
			continue
		}

		rep.Total++
		res := replayOne(ctx, client, base, rec, opts.Headers, ignore, opts.RedactContent)
		if res.Passed {
			rep.Passed++
		} else {
			rep.Failed++
		}
		rep.Entries = append(rep.Entries, res)
	}

	if rep.Total > 0 {
		rep.DiffRate = float64(rep.Failed) / float64(rep.Total)
	}
	return rep, nil
}

func isOmittedBody(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	om, ok := m["omitted"].(bool)
	return ok && om
}

func replayOne(
	ctx context.Context,
	client *http.Client,
	base string,
	rec Record,
	extraHeaders http.Header,
	ignore map[string]bool,
	redactContent bool,
) EntryResult {
	entry := EntryResult{
		Seq:            rec.Seq,
		Method:         rec.Method,
		Path:           rec.Path,
		ExpectedStatus: rec.Status,
	}

	target := base + rec.Path
	if rec.Query != nil && *rec.Query != "" {
		target += "?" + *rec.Query
	}

	var bodyReader io.Reader
	if rec.ReqBody != nil {
		switch x := rec.ReqBody.(type) {
		case string:
			bodyReader = strings.NewReader(x)
		default:
			raw, err := json.Marshal(x)
			if err != nil {
				entry.Error = fmt.Sprintf("marshal req_body: %v", err)
				return entry
			}
			bodyReader = bytes.NewReader(raw)
		}
	}

	req, err := http.NewRequestWithContext(ctx, rec.Method, target, bodyReader)
	if err != nil {
		entry.Error = fmt.Sprintf("new request: %v", err)
		return entry
	}
	if ct, ok := rec.ReqHeaders["content-type"]; ok && ct != "" && ct != Redacted {
		req.Header.Set("Content-Type", ct)
	}
	for k, vals := range extraHeaders {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		entry.Error = fmt.Sprintf("do request: %v", err)
		return entry
	}
	defer resp.Body.Close()

	entry.ActualStatus = resp.StatusCode
	actualBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		entry.Error = fmt.Sprintf("read body: %v", err)
		return entry
	}

	if entry.ActualStatus != entry.ExpectedStatus {
		entry.Diffs = append(entry.Diffs, Diff{
			Path:     "$status",
			Expected: entry.ExpectedStatus,
			Actual:   entry.ActualStatus,
		})
	}

	expNorm := NewNormalizer(redactContent).RedactValue(rec.ResBody)
	actNorm := NewNormalizer(redactContent).RedactBody(actualBytes)
	diffValues("$", expNorm, actNorm, ignore, &entry.Diffs)

	entry.Passed = len(entry.Diffs) == 0 && entry.Error == ""
	return entry
}

func makeIgnoreSet(fields []string) map[string]bool {
	out := make(map[string]bool, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			out[f] = true
		}
	}
	return out
}

func shouldIgnore(path, key string, ignore map[string]bool) bool {
	if len(ignore) == 0 {
		return false
	}
	if ignore[key] || ignore[path] {
		return true
	}
	trimmed := strings.TrimPrefix(path, "$.")
	return ignore[trimmed]
}

func diffValues(path string, expected, actual any, ignore map[string]bool, out *[]Diff) {
	if expMap, ok := expected.(map[string]any); ok {
		actMap, ok := actual.(map[string]any)
		if !ok {
			*out = append(*out, Diff{Path: path, Expected: expected, Actual: actual})
			return
		}
		keySet := make(map[string]struct{}, len(expMap)+len(actMap))
		for k := range expMap {
			keySet[k] = struct{}{}
		}
		for k := range actMap {
			keySet[k] = struct{}{}
		}
		keys := make([]string, 0, len(keySet))
		for k := range keySet {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			child := path + "." + k
			if shouldIgnore(child, k, ignore) {
				continue
			}
			ev, eok := expMap[k]
			av, aok := actMap[k]
			if !eok {
				*out = append(*out, Diff{Path: child, Expected: nil, Actual: av})
				continue
			}
			if !aok {
				*out = append(*out, Diff{Path: child, Expected: ev, Actual: nil})
				continue
			}
			diffValues(child, ev, av, ignore, out)
		}
		return
	}

	if expArr, ok := expected.([]any); ok {
		actArr, ok := actual.([]any)
		if !ok {
			*out = append(*out, Diff{Path: path, Expected: expected, Actual: actual})
			return
		}
		maxLen := len(expArr)
		if len(actArr) > maxLen {
			maxLen = len(actArr)
		}
		for i := 0; i < maxLen; i++ {
			child := fmt.Sprintf("%s[%d]", path, i)
			if i >= len(expArr) {
				*out = append(*out, Diff{Path: child, Expected: nil, Actual: actArr[i]})
				continue
			}
			if i >= len(actArr) {
				*out = append(*out, Diff{Path: child, Expected: expArr[i], Actual: nil})
				continue
			}
			diffValues(child, expArr[i], actArr[i], ignore, out)
		}
		return
	}

	if !equalScalar(expected, actual) {
		*out = append(*out, Diff{Path: path, Expected: expected, Actual: actual})
	}
}

func equalScalar(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if an, aok := asFloat(a); aok {
		if bn, bok := asFloat(b); bok {
			return an == bn
		}
		return false
	}
	return a == b
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func FormatSummary(r *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "golden-replay: total=%d passed=%d failed=%d skipped=%d diff_rate=%.2f%%\n",
		r.Total, r.Passed, r.Failed, r.Skipped, r.DiffRate*100)
	for _, e := range r.Entries {
		if e.Skipped || e.Passed {
			continue
		}
		if e.Error != "" {
			fmt.Fprintf(&b, "  FAIL #%d %s %s: error=%s\n", e.Seq, e.Method, e.Path, e.Error)
			continue
		}
		fmt.Fprintf(&b, "  FAIL #%d %s %s (status %d vs %d): %d diff(s)\n",
			e.Seq, e.Method, e.Path, e.ExpectedStatus, e.ActualStatus, len(e.Diffs))
		for _, d := range e.Diffs {
			fmt.Fprintf(&b, "    - %s: expected=%v actual=%v\n", d.Path, d.Expected, d.Actual)
		}
	}
	return b.String()
}
