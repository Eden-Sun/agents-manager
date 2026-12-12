//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
)

const rcmpSSHWrapper = `#!/bin/sh
dir="$AM_CMP_SSHDIR"
in=$(mktemp "$dir/stdin.XXXXXX")
cat > "$in"
tab=$(printf '\t')
rec="ARGV"
for a in "$@"; do rec="$rec$tab$a"; done
envs=$(env | grep '^AM_' | sort | tr '\n' "$tab")
rec="$rec
ENV$tab$envs
STDIN$tab$in
"
printf '%s' "$rec" >> "$dir/calls.log"
exec /usr/bin/ssh "$@" < "$in"
`

type rcmpSide struct {
	name       string
	bin        string
	root       string
	dataDir    string
	home       string
	sshDir     string
	base       string
	token      string
	lab        *remotelab.Lab
	cmd        *exec.Cmd
	exited     chan struct{}
	hookEnv    map[string]string
	transcript string
	observed   []string
}

func rcmpFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func rcmpStartSide(t *testing.T, name, bin string, lab *remotelab.Lab, herdr *fakeRemoteHerdrState) *rcmpSide {
	t.Helper()
	root := t.TempDir()
	s := &rcmpSide{
		name:    name,
		bin:     bin,
		root:    root,
		dataDir: filepath.Join(root, "data"),
		home:    lab.Home,
		sshDir:  filepath.Join(root, "ssh"),
		lab:     lab,
		exited:  make(chan struct{}),
		hookEnv: map[string]string{},
	}
	for _, d := range []string{s.dataDir, s.sshDir, filepath.Join(root, "wrap")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wrap := filepath.Join(root, "wrap")
	if err := os.WriteFile(filepath.Join(wrap, "ssh"), []byte(rcmpSSHWrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	port := rcmpFreePort(t)
	s.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	hc := lab.HostCfg()
	opts := make([]string, 0, len(hc.SSHOpts))
	for _, o := range hc.SSHOpts {
		opts = append(opts, strconv.Quote(o))
	}
	project := filepath.Join(lab.Home, "proj-cmp")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`[server]
listen = "127.0.0.1:%d"
herdr_session = %q
data_dir = %q

[[hosts]]
name = %q
ssh = %q
ssh_port = %d
ssh_opts = [%s]
herdr_session = %q

[[projects]]
id = "p-cmp"
path = %q
label = "p-cmp"
host = %q
`, port, hc.HerdrSession, s.dataDir, hc.Name, hc.SSH, hc.SSHPort, strings.Join(opts, ", "), hc.HerdrSession, project, hc.Name)
	if err := os.WriteFile(filepath.Join(s.dataDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var args []string
	if name == "rust" {
		args = []string{"serve", "--config", filepath.Join(s.dataDir, "config.toml")}
	} else {
		args = []string{"--live", "--data-dir", s.dataDir}
	}
	s.cmd = exec.Command(bin, args...)
	s.cmd.Dir = root
	s.cmd.Env = []string{
		"HOME=" + s.home,
		"PATH=" + wrap + ":/usr/bin:/bin",
		"TMPDIR=" + root,
		"AM_CMP_SSHDIR=" + s.sshDir,
		"AM_DATA_DIR=" + s.dataDir,
		"LANG=C.UTF-8",
	}
	logFile, err := os.Create(filepath.Join(root, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	s.cmd.Stdout, s.cmd.Stderr = logFile, logFile
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := s.cmd.Start(); err != nil {
		t.Fatalf("start %s daemon: %v", name, err)
	}
	pid := s.cmd.Process.Pid
	go func() {
		_ = s.cmd.Wait()
		close(s.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-s.exited:
		default:
			_ = syscall.Kill(pid, syscall.SIGTERM)
			select {
			case <-s.exited:
			case <-time.After(15 * time.Second):
				_ = syscall.Kill(pid, syscall.SIGKILL)
				<-s.exited
			}
		}
	})
	tokenPath := filepath.Join(s.dataDir, "ui-token")
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(tokenPath); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			s.token = string(bytes.TrimSpace(raw))
			break
		}
		select {
		case <-s.exited:
			raw, _ := os.ReadFile(filepath.Join(root, "daemon.log"))
			t.Fatalf("%s daemon exited early:\n%s", name, raw)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if s.token == "" {
		raw, _ := os.ReadFile(filepath.Join(root, "daemon.log"))
		t.Fatalf("%s: ui-token never appeared:\n%s", name, raw)
	}
	_ = herdr
	return s
}

func (s *rcmpSide) do(method, path string, body any) (int, []byte) {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, s.base+path, rd)
	req.Header.Set("X-AM-Token", s.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (s *rcmpSide) observe(step string, code int, body []byte) {
	s.observed = append(s.observed, fmt.Sprintf("%s -> %d", step, code))
	_ = body
}

func rcmpWait(t *testing.T, s *rcmpSide, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	raw, _ := os.ReadFile(filepath.Join(s.root, "daemon.log"))
	calls, _ := os.ReadFile(filepath.Join(s.sshDir, "calls.log"))
	t.Fatalf("%s: timed out waiting for %s\n--- ssh calls tail ---\n%s\n--- daemon.log tail ---\n%s", s.name, desc, rcmpTail(calls, 3000), rcmpTail(raw, 4000))
}

func rcmpTail(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	return b[len(b)-n:]
}

func rcmpFindBotDir(home, botID string) string {
	var found string
	_ = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if !d.IsDir() && d.Name() == "hook.sh" && filepath.Base(filepath.Dir(path)) == botID {
			found = filepath.Dir(path)
		}
		return nil
	})
	return found
}

func rcmpScenario(t *testing.T, s *rcmpSide, herdrFor func(*rcmpSide) *fakeRemoteHerdrState) {
	t.Helper()
	lab := s.lab
	hostName := lab.HostCfg().Name
	s.transcript = filepath.Join(lab.Home, ".claude", "projects", "proj-cmp", "sess-1.jsonl")

	rcmpWait(t, s, 60*time.Second, "host connected", func() bool {
		code, body := s.do(http.MethodGet, "/api/state", nil)
		return code == http.StatusOK && bytes.Contains(body, []byte(hostName)) && bytes.Contains(body, []byte(`"connected":true`))
	})
	s.observe("host connected", 200, nil)

	var code int
	var body []byte
	rcmpWait(t, s, 60*time.Second, "bot create accepted (not starting)", func() bool {
		code, body = s.do(http.MethodPost, "/api/projects/p-cmp/bots", map[string]any{"name": "rem-bot", "kind": "claude", "autostart": true})
		return code != http.StatusServiceUnavailable
	})
	s.observe("create bot", code, body)
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("%s create bot: %d %s", s.name, code, body)
	}
	var created map[string]any
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	botID, _ := created["bot_id"].(string)
	if botID == "" {
		t.Fatalf("%s: no bot_id in %s", s.name, body)
	}
	code, body = s.do(http.MethodPost, "/api/bots/"+botID+"/start", map[string]any{})
	s.observe("start bot", code, body)

	herdr := herdrFor(s)
	rcmpWait(t, s, 60*time.Second, "remote hook installed and pane up", func() bool {
		if rcmpFindBotDir(s.lab.Home, botID) == "" {
			return false
		}
		herdr.mu.Lock()
		defer herdr.mu.Unlock()
		for _, a := range herdr.agents {
			if a.Env["AM_BOT_ID"] == botID {
				return true
			}
		}
		return false
	})

	code, body = s.do(http.MethodPost, "/api/bots/"+botID+"/prompt", map[string]any{"text": "hello first"})
	s.observe("prompt", code, body)
	rcmpWait(t, s, 30*time.Second, "FIRST_REMOTE_REPLY in messages", func() bool {
		code, body := s.do(http.MethodGet, "/api/bots/"+botID+"/messages", nil)
		return code == http.StatusOK && bytes.Contains(body, []byte("FIRST_REMOTE_REPLY"))
	})
	s.observe("reply visible", 200, nil)

	lab.StopSSHD()
	rcmpWait(t, s, 30*time.Second, "host disconnected", func() bool {
		code, body := s.do(http.MethodGet, "/api/state", nil)
		return code == http.StatusOK && bytes.Contains(body, []byte(`"connected":false`))
	})
	s.observe("host disconnected", 200, nil)
	s.replayHook(t, botID, "REPLAYED_AFTER_RECONNECT")
	lab.StartSSHD()
	rcmpWait(t, s, 60*time.Second, "replayed reply after reconnect", func() bool {
		code, body := s.do(http.MethodGet, "/api/bots/"+botID+"/messages", nil)
		return code == http.StatusOK && bytes.Contains(body, []byte("REPLAYED_AFTER_RECONNECT"))
	})
	s.observe("replay visible", 200, nil)

	code, body = s.do(http.MethodPost, "/api/bots/"+botID+"/attachments?name=note.txt", nil)
	s.observe("attachment (empty body, expect refusal)", code, body)
	code, body = s.do(http.MethodPost, "/api/bots/"+botID+"/stop", map[string]any{})
	s.observe("stop bot", code, body)
	code, body = s.do(http.MethodDelete, "/api/bots/"+botID, nil)
	s.observe("delete bot", code, body)
}

func (s *rcmpSide) replayHook(t *testing.T, botID, reply string) {
	t.Helper()
	dir := rcmpFindBotDir(s.lab.Home, botID)
	if dir == "" {
		t.Fatalf("%s: no bot dir for replay", s.name)
	}
	appendClaudeAssistantJSONL(t, s.transcript, "sess-1", "u2", "m2", reply)
	runRemoteStopHook(t, s.lab.Home, filepath.Join(dir, "hook.sh"), botID, s.hookEnv["AM_HOOK_TOKEN"], "sess-1", s.transcript, reply, s.hookEnv)
}

type rcmpNorm struct {
	pairs []string
	ids   map[string]string
	re    []*regexp.Regexp
}

var rcmpIDRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9A-HJKMNP-TV-Z]{26}`)
var rcmpTSRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)
var rcmpInstRe = regexp.MustCompile(`instances/[0-9a-f]{16}`)
var rcmpCtlRe = regexp.MustCompile(`agents-manager-1000-[0-9a-f]{16}`)
var rcmpMSRe = regexp.MustCompile(`\.1[0-9]{12}\b`)
var rcmpTokRe = regexp.MustCompile(`\b[0-9a-f]{32,}\b`)

func (n *rcmpNorm) apply(s string) string {
	for i := 0; i+1 < len(n.pairs); i += 2 {
		if n.pairs[i] != "" {
			s = strings.ReplaceAll(s, n.pairs[i], n.pairs[i+1])
		}
	}
	s = rcmpInstRe.ReplaceAllString(s, "instances/<INST>")
	s = rcmpCtlRe.ReplaceAllString(s, "agents-manager-1000-<CTL>")
	s = rcmpMSRe.ReplaceAllString(s, ".<MS>")
	s = rcmpTSRe.ReplaceAllString(s, "<TS>")
	s = rcmpTokRe.ReplaceAllString(s, "<HEX>")
	return rcmpIDRe.ReplaceAllStringFunc(s, func(id string) string {
		if v, ok := n.ids[id]; ok {
			return v
		}
		v := fmt.Sprintf("<ID%d>", len(n.ids)+1)
		n.ids[id] = v
		return v
	})
}

func rcmpNormalizer(s *rcmpSide, botIDs ...string) *rcmpNorm {
	_ = botIDs
	return &rcmpNorm{
		pairs: []string{
			s.lab.Home, "<HOME>",
			s.lab.Dir, "<LABDIR>",
			s.root, "<ROOT>",
			s.dataDir, "<DATA>",
			s.token, "<UITOKEN>",
			strconv.Itoa(s.lab.Port), "<SSHPORT>",
		},
		ids: map[string]string{},
	}
}

func rcmpSSHCalls(t *testing.T, s *rcmpSide, n *rcmpNorm) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.sshDir, "calls.log"))
	if err != nil {
		return []string{"(no ssh calls: " + err.Error() + ")"}
	}
	var out []string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(cur, "\n"))
		}
		cur = nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "ARGV\t"):
			flush()
			cur = append(cur, n.apply(line))
		case strings.HasPrefix(line, "ENV\t"), line == "ENV":
			cur = append(cur, n.apply(line))
		case strings.HasPrefix(line, "STDIN\t"):
			body, _ := os.ReadFile(strings.TrimPrefix(line, "STDIN\t"))
			cur = append(cur, "stdin: "+n.apply(string(body)))
			flush()
		}
	}
	flush()
	sort.Strings(out)
	return out
}

func rcmpRemoteTree(t *testing.T, s *rcmpSide, n *rcmpNorm) (map[string]string, map[string]string) {
	t.Helper()
	hashes := map[string]string{}
	bodies := map[string]string{}
	_ = filepath.WalkDir(s.lab.Home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(s.lab.Home, path)
		if d.IsDir() {
			if rel == ".ssh" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Mode()&fs.ModeSocket != 0 {
			return nil
		}
		if strings.HasPrefix(rel, ".ssh") || strings.Contains(rel, "authorized_keys") || strings.Contains(rel, "known_hosts") {
			return nil
		}
		raw, _ := os.ReadFile(path)
		body := n.apply(string(raw))
		sum := sha256.Sum256([]byte(body))
		key := n.apply(rel)
		hashes[key] = hex.EncodeToString(sum[:8])
		bodies[key] = body
		return nil
	})
	return hashes, bodies
}

func rcmpDiffTree(t *testing.T, rh, gh map[string]string, rb, gb map[string]string) {
	t.Helper()
	keys := map[string]bool{}
	for k := range rh {
		keys[k] = true
	}
	for k := range gh {
		keys[k] = true
	}
	var names []string
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	var out strings.Builder
	for _, k := range names {
		if rh[k] == gh[k] {
			continue
		}
		fmt.Fprintf(&out, "%s\n  rust hash=%s\n  go   hash=%s\n", k, rh[k], gh[k])
		if dump := os.Getenv("AM_CMP_DUMP"); dump != "" {
			safe := strings.NewReplacer("/", "_", "<", "", ">", "").Replace(k)
			_ = os.WriteFile(filepath.Join(dump, "rust-"+safe), []byte(rb[k]), 0o644)
			_ = os.WriteFile(filepath.Join(dump, "go-"+safe), []byte(gb[k]), 0o644)
		}
		if rh[k] != "" && gh[k] != "" {
			fmt.Fprintf(&out, "  rust body: %s\n  go   body: %s\n", truncRcmp(rb[k], 900), truncRcmp(gb[k], 900))
		}
	}
	if out.Len() > 0 {
		t.Errorf("remote files differ:\n%s", out.String())
	}
}

func truncRcmp(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func rcmpDBDump(t *testing.T, s *rcmpSide, n *rcmpNorm) []string {
	t.Helper()
	var dbs []string
	_ = filepath.WalkDir(s.dataDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(path, ".db") || strings.HasSuffix(path, ".sqlite")) {
			dbs = append(dbs, path)
		}
		return nil
	})
	sort.Strings(dbs)
	var out []string
	for _, p := range dbs {
		rel, _ := filepath.Rel(s.dataDir, p)
		db, err := sql.Open("sqlite", "file:"+p+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		tables, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for tables.Next() {
			var name string
			_ = tables.Scan(&name)
			names = append(names, name)
		}
		tables.Close()
		for _, name := range names {
			rows, err := db.Query(`SELECT * FROM "` + name + `"`)
			if err != nil {
				t.Fatal(err)
			}
			cols, _ := rows.Columns()
			var lines []string
			for rows.Next() {
				vals := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				_ = rows.Scan(ptrs...)
				parts := make([]string, len(vals))
				for i, v := range vals {
					switch x := v.(type) {
					case nil:
						parts[i] = "NULL"
					case []byte:
						parts[i] = fmt.Sprintf("blob:%d", len(x))
					default:
						parts[i] = fmt.Sprint(x)
					}
				}
				lines = append(lines, n.apply(strings.Join(parts, " | ")))
			}
			rows.Close()
			sort.Strings(lines)
			out = append(out, "table "+rel+"/"+name+" cols="+strings.Join(cols, ","))
			for _, l := range lines {
				out = append(out, "  "+l)
			}
		}
		_ = db.Close()
	}
	return out
}

func rcmpDiff(t *testing.T, label string, a, b []string) {
	t.Helper()
	if strings.Join(a, "\n") == strings.Join(b, "\n") {
		return
	}
	var out strings.Builder
	max := len(a)
	if len(b) > max {
		max = len(b)
	}
	for i := 0; i < max; i++ {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			fmt.Fprintf(&out, "line %d\n  rust: %s\n  go:   %s\n", i, x, y)
		}
	}
	t.Errorf("%s differs:\n%s", label, out.String())
}

func TestRemoteRustCmpScenario(t *testing.T) {
	rustBin := strings.TrimSpace(os.Getenv("AM_CMP_RUST_BIN"))
	goBin := strings.TrimSpace(os.Getenv("AM_CMP_GO_BIN"))
	if rustBin == "" || goBin == "" {
		t.Skip("AM_CMP_RUST_BIN and AM_CMP_GO_BIN not set")
	}

	rustLab := remotelab.Start(t)
	rcmpFakeClaude(t, rustLab)
	rust := rcmpStartSide(t, "rust", rustBin, rustLab, nil)
	rustHerdr := newFakeRemoteHerdrState(rustLab, func(agent *fakeRemoteAgent, _ string) {
		rust.hookEnv = copyEnv(agent.Env)
		rust.replayHookFirst(t, agent.Env)
	})
	rustHerdr.register(rustLab.Herdr)
	rcmpScenario(t, rust, func(*rcmpSide) *fakeRemoteHerdrState { return rustHerdr })

	goLab := remotelab.Start(t)
	rcmpFakeClaude(t, goLab)
	gosd := rcmpStartSide(t, "go", goBin, goLab, nil)
	goHerdr := newFakeRemoteHerdrState(goLab, func(agent *fakeRemoteAgent, _ string) {
		gosd.hookEnv = copyEnv(agent.Env)
		gosd.replayHookFirst(t, agent.Env)
	})
	goHerdr.register(goLab.Herdr)
	rcmpScenario(t, gosd, func(*rcmpSide) *fakeRemoteHerdrState { return goHerdr })

	rn := rcmpNormalizer(rust)
	gn := rcmpNormalizer(gosd)
	rcmpDiff(t, "observed steps", rust.observed, gosd.observed)
	rcmpDiff(t, "ssh calls", rcmpSSHCalls(t, rust, rn), rcmpSSHCalls(t, gosd, gn))
	rh, rb := rcmpRemoteTree(t, rust, rn)
	gh, gb := rcmpRemoteTree(t, gosd, gn)
	rcmpDiffTree(t, rh, gh, rb, gb)
	rcmpDiff(t, "database", rcmpDBDump(t, rust, rn), rcmpDBDump(t, gosd, gn))
}

func rcmpFakeClaude(t *testing.T, lab *remotelab.Lab) {
	t.Helper()
	body := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"2.1.0 (Claude Code)\"; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(lab.Bin, "claude"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func copyEnv(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s *rcmpSide) replayHookFirst(t *testing.T, env map[string]string) {
	t.Helper()
	botID := env["AM_BOT_ID"]
	dir := rcmpFindBotDir(s.lab.Home, botID)
	if dir == "" {
		return
	}
	appendClaudeAssistantJSONL(t, s.transcript, "sess-1", "u1", "m1", "FIRST_REMOTE_REPLY")
	runRemoteStopHook(t, s.lab.Home, filepath.Join(dir, "hook.sh"), botID, env["AM_HOOK_TOKEN"], "sess-1", s.transcript, "FIRST_REMOTE_REPLY", env)
}
