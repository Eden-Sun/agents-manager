//go:build p3soak && linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const soakToken = "p3-soak-ui-token"

const soakRootToken = "/shadow-rec"

type soakRequest struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Query  *string         `json:"query"`
	Body   json.RawMessage `json:"req_body"`
}

type soakSample struct {
	T          float64 `json:"t"`
	Goroutines int     `json:"goroutines"`
	HeapInuse  uint64  `json:"heap_inuse"`
	RSS        uint64  `json:"rss"`
	FDs        int     `json:"fds"`
	DBBytes    int64   `json:"db_bytes"`
	Requests   int64   `json:"requests"`
	Errors     int64   `json:"errors"`
	Stalls     int64   `json:"stalls"`
}

type soakCheck struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Limit float64 `json:"limit"`
	Pass  bool    `json:"pass"`
	Rule  string  `json:"rule"`
	Unit  string  `json:"unit"`
}

type soakResult struct {
	DurationSeconds float64          `json:"duration_seconds"`
	WarmupSeconds   float64          `json:"warmup_seconds"`
	Fixtures        []string         `json:"fixtures"`
	ReplayRequests  int              `json:"replay_requests_per_cycle"`
	ReadRoutes      int              `json:"read_routes"`
	Cycles          int64            `json:"replay_cycles"`
	Requests        int64            `json:"requests"`
	Statuses        map[string]int64 `json:"statuses"`
	Errors          int64            `json:"errors"`
	ErrorSamples    []string         `json:"error_samples"`
	Stalls          int64            `json:"stalls"`
	UpstreamCalls   int64            `json:"upstream_calls"`
	BaseGoroutines  int              `json:"goroutines_before_start"`
	AfterGoroutines int              `json:"goroutines_after_shutdown"`
	ShutdownSeconds float64          `json:"shutdown_seconds"`
	RunError        string           `json:"run_error,omitempty"`
	Samples         []soakSample     `json:"samples"`
	CoreTables      []p3CoreTables   `json:"core_tables"`
	Checks          []soakCheck      `json:"checks"`
	Pass            bool             `json:"pass"`
}

func soakEnvDuration(name string, def time.Duration) time.Duration {
	if v := os.Getenv(name); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func soakRSS() uint64 {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "VmRSS:" {
			kb, _ := strconv.ParseUint(f[1], 10, 64)
			return kb * 1024
		}
	}
	return 0
}

func soakFDs() int {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(ents)
}

func soakDBBytes(paths ...string) int64 {
	var n int64
	for _, p := range paths {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if st, err := os.Stat(p + suffix); err == nil {
				n += st.Size()
			}
		}
	}
	return n
}

func soakLoadFixture(t *testing.T, dir string) (string, []soakRequest) {
	t.Helper()
	var seed string
	if raw, err := os.ReadFile(filepath.Join(dir, "init.sql")); err == nil {
		seed = string(raw)
	}
	f, err := os.Open(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		t.Fatalf("fixture %s: %v", filepath.Base(dir), err)
	}
	defer f.Close()
	var reqs []soakRequest
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var head struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(sc.Bytes(), &head) != nil || head.Kind != "http" {
			continue
		}
		var r soakRequest
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Method != "" && strings.HasPrefix(r.Path, "/") {
			reqs = append(reqs, r)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return seed, reqs
}

func soakReadRoutes() []string {
	var out []string
	for _, p := range routes.Patterns() {
		method, path, ok := strings.Cut(p, " ")
		if ok && method == http.MethodGet && strings.HasPrefix(path, "/api/") && !strings.Contains(path, "{") && !strings.HasSuffix(path, "/events") && path != "/api/ws" {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func soakMedian(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	sort.Float64s(s)
	if len(s)%2 == 0 {
		return (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return s[len(s)/2]
}

func soakWindow(samples []soakSample, warmup float64, f func(soakSample) float64) (first, last []float64) {
	var steady []float64
	for _, s := range samples {
		if s.T >= warmup {
			steady = append(steady, f(s))
		}
	}
	if len(steady) == 0 {
		return nil, nil
	}
	n := max(1, len(steady)/10)
	return steady[:n], steady[len(steady)-n:]
}

func soakJudge(res *soakResult) {
	g := func(s soakSample) float64 { return float64(s.Goroutines) }
	rss := func(s soakSample) float64 { return float64(s.RSS) / (1 << 20) }
	fd := func(s soakSample) float64 { return float64(s.FDs) }
	dbb := func(s soakSample) float64 { return float64(s.DBBytes) / (1 << 20) }
	gf, gl := soakWindow(res.Samples, res.WarmupSeconds, g)
	rf, rl := soakWindow(res.Samples, res.WarmupSeconds, rss)
	ff, fl := soakWindow(res.Samples, res.WarmupSeconds, fd)
	df, dl := soakWindow(res.Samples, res.WarmupSeconds, dbb)
	rssBase := soakMedian(rf)
	add := func(c soakCheck) { res.Checks = append(res.Checks, c) }
	add(soakCheck{Name: "goroutine 成長", Value: soakMedian(gl) - soakMedian(gf), Limit: 50, Unit: "個", Rule: "暖機後最後 10% 樣本中位數 − 最前 10% 中位數 ≤ 50"})
	add(soakCheck{Name: "關機後殘留 goroutine", Value: float64(res.AfterGoroutines - res.BaseGoroutines), Limit: 10, Unit: "個", Rule: "shutdown 後 goroutine 數 − 啟動前 ≤ 10"})
	add(soakCheck{Name: "RSS 成長", Value: soakMedian(rl) - rssBase, Limit: rssBase*0.25 + 32, Unit: "MiB", Rule: "最後 10% 中位數 − 最前 10% 中位數 ≤ 基準 25% + 32 MiB"})
	add(soakCheck{Name: "fd 成長", Value: slices.Max(append([]float64{0}, fl...)) - slices.Max(append([]float64{0}, ff...)), Limit: 16, Unit: "個", Rule: "最後 10% 最大值 − 最前 10% 最大值 ≤ 16"})
	add(soakCheck{Name: "shadow DB 成長", Value: soakMedian(dl) - soakMedian(df), Limit: 64, Unit: "MiB", Rule: "DB＋WAL 最後 10% 中位數 − 最前 10% 中位數 ≤ 64 MiB"})
	add(soakCheck{Name: "請求錯誤", Value: float64(res.Errors), Limit: 0, Unit: "次", Rule: "連線錯誤與 Go 自己回的 5xx（502／503 以外）＝ 0"})
	add(soakCheck{Name: "卡住（疑似死鎖）", Value: float64(res.Stalls), Limit: 0, Unit: "次", Rule: "單一請求超過 30 秒沒回 ＝ 0，且關機在 60 秒內結束"})
	changed := 0
	for _, ct := range res.CoreTables {
		changed += len(ct.Changed)
		if ct.Error != "" {
			changed++
		}
	}
	if len(res.CoreTables) == 0 {
		changed++
	}
	add(soakCheck{Name: "核心表零寫入", Value: float64(changed), Limit: 0, Unit: "表", Rule: "shadow 來源快照與 live 資料目錄 DB 逐表 rowcount＋max(rowid)＋內容雜湊，啟動前與關機後相同（量不到算 1）"})
	add(soakCheck{Name: "負載有跑", Value: float64(res.Requests), Limit: 1, Unit: "次", Rule: "總請求數 ≥ 1（≥ 判定）"})
	res.Pass = true
	for i := range res.Checks {
		c := &res.Checks[i]
		if c.Name == "負載有跑" {
			c.Pass = c.Value >= c.Limit
		} else {
			c.Pass = c.Value <= c.Limit
		}
		if c.Name == "卡住（疑似死鎖）" && res.ShutdownSeconds > 60 {
			c.Pass = false
		}
		res.Pass = res.Pass && c.Pass
	}
}

func TestP3Soak(t *testing.T) {
	duration := soakEnvDuration("AM_P3_SOAK_DURATION", time.Hour)
	interval := soakEnvDuration("AM_P3_SOAK_SAMPLE", 10*time.Second)
	warmup := soakEnvDuration("AM_P3_SOAK_WARMUP", min(5*time.Minute, duration/6))
	workers := 8
	if v, err := strconv.Atoi(os.Getenv("AM_P3_SOAK_READERS")); err == nil && v > 0 {
		workers = v
	}

	res := soakResult{DurationSeconds: duration.Seconds(), WarmupSeconds: warmup.Seconds(), Statuses: map[string]int64{}}
	defer func() {
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("P3SOAK " + string(b))
	}()

	var seeds []string
	var replay []soakRequest
	for _, dir := range strings.Split(os.Getenv("AM_P3_SOAK_FIXTURES"), ":") {
		if dir == "" {
			continue
		}
		seed, reqs := soakLoadFixture(t, dir)
		seeds = append(seeds, seed)
		replay = append(replay, reqs...)
		res.Fixtures = append(res.Fixtures, filepath.Base(filepath.Dir(dir))+"/"+filepath.Base(dir))
	}
	res.ReplayRequests = len(replay)
	reads := soakReadRoutes()
	res.ReadRoutes = len(reads)

	soakRoot := t.TempDir()
	seed := strings.ReplaceAll(strings.Join(seeds, "\n"), soakRootToken, soakRoot)
	for i := range replay {
		replay[i].Body = bytes.ReplaceAll(replay[i].Body, []byte(soakRootToken), []byte(soakRoot))
	}
	dataDir, _ := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+seed+"\nPRAGMA foreign_keys=ON;")
	if err := os.WriteFile(filepath.Join(dataDir, "ui-token"), []byte(soakToken), 0o600); err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(dataDir)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	src.Close()
	watched := []struct{ label, path string }{{"shadow_source", shadowPath}, {"live", db.Path(dataDir)}}
	befores := make([]map[string]p3TableSum, len(watched))
	beforeErrs := make([]error, len(watched))
	for i, w := range watched {
		befores[i], beforeErrs[i] = p3TableSums(w.path)
	}

	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer upstream.Close()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	l.Close()

	runtime.GC()
	res.BaseGoroutines = runtime.NumGoroutine()
	runDone := make(chan error, 1)
	go func() {
		runDone <- run([]string{"--port", port, "--data-dir", dataDir, "--upstream", upstream.URL, "--shadow-db", shadowPath, "--shadow-run"})
	}()
	client := &http.Client{Timeout: 30 * time.Second}
	base := "http://" + addr
	up := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		select {
		case err := <-runDone:
			res.RunError = fmt.Sprint(err)
			t.Fatalf("daemon exited during startup: %v", err)
		default:
		}
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			c.Close()
			up = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !up {
		t.Fatal("daemon never listened")
	}

	var requests, errs, stalls, cycles atomic.Int64
	var mu sync.Mutex
	do := func(method, path string, query *string, body []byte) {
		u := base + path
		if query != nil && *query != "" {
			u += "?" + *query
		}
		var rd io.Reader
		if len(body) > 0 && string(body) != "null" {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, u, rd)
		if err != nil {
			return
		}
		req.Header.Set("X-AM-Token", soakToken)
		if rd != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		requests.Add(1)
		resp, err := client.Do(req)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				stalls.Add(1)
			} else {
				errs.Add(1)
			}
			mu.Lock()
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, method+" "+path+": "+err.Error())
			}
			mu.Unlock()
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		mu.Lock()
		res.Statuses[strconv.Itoa(resp.StatusCode)]++
		if resp.StatusCode >= 500 && resp.StatusCode != http.StatusBadGateway && resp.StatusCode != http.StatusServiceUnavailable {
			errs.Add(1)
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, fmt.Sprintf("%s %s: %d", method, path, resp.StatusCode))
			}
		}
		mu.Unlock()
	}

	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()
	var wg sync.WaitGroup
	if len(replay) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				for _, r := range replay {
					if ctx.Err() != nil {
						return
					}
					do(r.Method, r.Path, r.Query, r.Body)
					time.Sleep(5 * time.Millisecond)
				}
				cycles.Add(1)
			}
		}()
	}
	for w := 0; w < workers && len(reads) > 0; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; ctx.Err() == nil; i++ {
				do(http.MethodGet, reads[i%len(reads)], nil, nil)
				time.Sleep(20 * time.Millisecond)
			}
		}(w)
	}

	began := time.Now()
	sample := func() {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		s := soakSample{
			T:          time.Since(began).Seconds(),
			Goroutines: runtime.NumGoroutine(),
			HeapInuse:  ms.HeapInuse,
			RSS:        soakRSS(),
			FDs:        soakFDs(),
			DBBytes:    soakDBBytes(shadowPath, db.Path(dataDir)),
			Requests:   requests.Load(),
			Errors:     errs.Load(),
			Stalls:     stalls.Load(),
		}
		mu.Lock()
		res.Samples = append(res.Samples, s)
		mu.Unlock()
	}
	tick := time.NewTicker(interval)
	sample()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err := <-runDone:
			res.RunError = fmt.Sprint(err)
			cancel()
			break loop
		case <-tick.C:
			sample()
		}
	}
	tick.Stop()
	wg.Wait()
	sample()

	if res.RunError == "" {
		stopAt := time.Now()
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case err := <-runDone:
			if err != nil {
				res.RunError = err.Error()
			}
		case <-time.After(90 * time.Second):
			res.RunError = "shutdown did not finish within 90s"
		}
		res.ShutdownSeconds = time.Since(stopAt).Seconds()
	}
	client.CloseIdleConnections()
	upstream.CloseClientConnections()
	time.Sleep(2 * time.Second)
	runtime.GC()
	res.AfterGoroutines = runtime.NumGoroutine()
	res.Cycles, res.Requests, res.Errors, res.Stalls = cycles.Load(), requests.Load(), errs.Load(), stalls.Load()
	res.UpstreamCalls = upstreamCalls.Load()
	for i, w := range watched {
		res.CoreTables = append(res.CoreTables, p3CompareTables(w.label, befores[i], beforeErrs[i], w.path))
	}
	soakJudge(&res)
	if res.RunError != "" {
		res.Pass = false
	}
	if !res.Pass {
		t.Errorf("soak verdict failed; see P3SOAK checks")
	}
}
