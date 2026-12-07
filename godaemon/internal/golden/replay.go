package golden

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

type Options struct {
	InputPath     string
	BaseURL       string
	CompareURL    string
	Headers       http.Header
	IgnoreFields  []string
	Methods       []string
	ULIDMap       map[string]string
	FloatULP      uint64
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
	ResolvedPath   string `json:"resolved_path,omitempty"`
	ExpectedStatus int    `json:"expected_status"`
	ActualStatus   int    `json:"actual_status"`
	Passed         bool   `json:"passed"`
	Skipped        bool   `json:"skipped,omitempty"`
	SkipReason     string `json:"skip_reason,omitempty"`
	Error          string `json:"error,omitempty"`
	Diffs          []Diff `json:"diffs,omitempty"`
}

type Report struct {
	Input      string        `json:"input"`
	BaseURL    string        `json:"base_url"`
	CompareURL string        `json:"compare_url,omitempty"`
	Total      int           `json:"total"`
	Passed     int           `json:"passed"`
	Failed     int           `json:"failed"`
	Skipped    int           `json:"skipped"`
	DiffRate   float64       `json:"diff_rate"`
	Entries    []EntryResult `json:"entries"`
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
	compareBase := strings.TrimRight(opts.CompareURL, "/")
	methodAllow := make(map[string]bool, len(opts.Methods))
	for _, m := range opts.Methods {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m != "" {
			methodAllow[m] = true
		}
	}
	ignore := makeIgnoreSet(opts.IgnoreFields)
	replacer := makeULIDReplacer(opts.ULIDMap)

	rep := &Report{
		Input:      opts.InputPath,
		BaseURL:    base,
		CompareURL: compareBase,
		Entries:    make([]EntryResult, 0, len(records)),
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
		res := replayOne(ctx, client, base, compareBase, rec, opts.Headers, ignore, replacer, opts.FloatULP, opts.RedactContent)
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

func makeULIDReplacer(m map[string]string) *strings.Replacer {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	pairs := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		pairs = append(pairs, k, m[k])
	}
	return strings.NewReplacer(pairs...)
}

func isOmittedBody(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	om, ok := m["omitted"].(bool)
	return ok && om
}

func doRequest(
	ctx context.Context,
	client *http.Client,
	target string,
	method string,
	reqBody any,
	reqHeaders map[string]string,
	extraHeaders http.Header,
) (int, []byte, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		switch x := reqBody.(type) {
		case string:
			bodyReader = strings.NewReader(x)
		default:
			raw, err := json.Marshal(x)
			if err != nil {
				return 0, nil, fmt.Errorf("marshal req_body: %w", err)
			}
			bodyReader = bytes.NewReader(raw)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return 0, nil, fmt.Errorf("new request: %w", err)
	}
	if ct, ok := reqHeaders["content-type"]; ok && ct != "" && ct != Redacted {
		req.Header.Set("Content-Type", ct)
	}
	for k, vals := range extraHeaders {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read body: %w", err)
	}
	return resp.StatusCode, body, nil
}

func replayOne(
	ctx context.Context,
	client *http.Client,
	base string,
	compareBase string,
	rec Record,
	extraHeaders http.Header,
	ignore map[string]bool,
	replacer *strings.Replacer,
	floatULP uint64,
	redactContent bool,
) EntryResult {
	entry := EntryResult{
		Seq:            rec.Seq,
		Method:         rec.Method,
		Path:           rec.Path,
		ExpectedStatus: rec.Status,
	}

	resolvedPath := rec.Path
	resolvedQuery := ""
	if rec.Query != nil {
		resolvedQuery = *rec.Query
	}
	if replacer != nil {
		resolvedPath = replacer.Replace(resolvedPath)
		resolvedQuery = replacer.Replace(resolvedQuery)
	}
	if resolvedPath != rec.Path {
		entry.ResolvedPath = resolvedPath
	}

	suffix := resolvedPath
	if resolvedQuery != "" {
		suffix += "?" + resolvedQuery
	}

	actualStatus, actualBytes, err := doRequest(ctx, client, base+suffix, rec.Method, rec.ReqBody, rec.ReqHeaders, extraHeaders)
	if err != nil {
		entry.Error = err.Error()
		return entry
	}
	entry.ActualStatus = actualStatus

	var expNorm any
	if compareBase != "" {
		expStatus, expBytes, err := doRequest(ctx, client, compareBase+suffix, rec.Method, rec.ReqBody, rec.ReqHeaders, extraHeaders)
		if err != nil {
			entry.Error = fmt.Sprintf("compare %v", err)
			return entry
		}
		entry.ExpectedStatus = expStatus
		expNorm = NewNormalizer(redactContent).RedactBody(expBytes)
	} else {
		expNorm = NewNormalizer(redactContent).RedactValue(rec.ResBody)
	}

	if entry.ActualStatus != entry.ExpectedStatus {
		entry.Diffs = append(entry.Diffs, Diff{
			Path:     "$status",
			Expected: entry.ExpectedStatus,
			Actual:   entry.ActualStatus,
		})
	}

	actNorm := NewNormalizer(redactContent).RedactBody(actualBytes)
	diffValues("$", expNorm, actNorm, ignore, floatULP, &entry.Diffs)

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

func diffValues(path string, expected, actual any, ignore map[string]bool, floatULP uint64, out *[]Diff) {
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
			diffValues(child, ev, av, ignore, floatULP, out)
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
			diffValues(child, expArr[i], actArr[i], ignore, floatULP, out)
		}
		return
	}

	if !equalScalar(expected, actual, floatULP) {
		*out = append(*out, Diff{Path: path, Expected: expected, Actual: actual})
	}
}

func equalScalar(a, b any, floatULP uint64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if ai, aok := asInt64(a); aok {
		if bi, bok := asInt64(b); bok {
			return ai == bi
		}
	}
	if an, aok := asFloat(a); aok {
		if bn, bok := asFloat(b); bok {
			return floatsWithinULP(an, bn, floatULP)
		}
		return false
	}
	return a == b
}

func floatsWithinULP(a, b float64, maxULP uint64) bool {
	if a == b {
		return true
	}
	if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) {
		return false
	}
	if maxULP == 0 {
		return false
	}
	if math.Signbit(a) != math.Signbit(b) {
		return false
	}
	ab := math.Float64bits(a)
	bb := math.Float64bits(b)
	var diff uint64
	if ab > bb {
		diff = ab - bb
	} else {
		diff = bb - ab
	}
	return diff <= maxULP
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
