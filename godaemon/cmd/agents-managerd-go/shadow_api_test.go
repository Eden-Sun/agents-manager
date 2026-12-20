package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func shadowAPI(t *testing.T) (*core, http.Handler, map[string]string) {
	t.Helper()
	c := shadowCore(t, func(o *options) { o.serveAPI = true })
	t.Cleanup(func() { c.shutdown(nil) })
	raw, err := os.ReadFile(filepath.Join(c.shadowRoot, shadowUITokenFile))
	if err != nil {
		t.Fatal(err)
	}
	seedRunningBot(t, c)
	h := shadowHandler(fstest.MapFS{"index.html": {Data: []byte("<html>")}}, func() bool { return true })
	return c, h, map[string]string{"X-AM-Token": strings.TrimSpace(string(raw))}
}

func wholeTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			out[p] = "dir"
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			out[p], err = os.Readlink(p)
			return err
		}
		raw, err := os.ReadFile(p)
		out[p] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWhatOnlyRustCouldAnswerIsRefusedWithItsMethodAndRoute(t *testing.T) {
	_, h, ui := shadowAPI(t)
	for _, c := range []struct {
		method, path, reason string
		route                any
	}{
		{http.MethodPost, "/api/release-triage/auto", shadowNoUpstream, "/api/release-triage/auto"},
		{http.MethodPost, "/api/release-triage/publish", shadowNoUpstream, "/api/release-triage/publish"},
		{http.MethodPost, "/api/fs/dirs", shadowRefused, "/api/fs/dirs"},
		{http.MethodGet, "/build-slots/x", shadowNoUpstream, nil},
	} {
		code, got := daemonCall(t, h, c.method, c.path, ui, map[string]any{})
		want := map[string]any{"error": "unavailable", "reason": c.reason, "method": c.method, "route": c.route, "registered": c.route != nil}
		if code != http.StatusServiceUnavailable || !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s = %d %v, want 503 %v", c.method, c.path, code, got, want)
		}
	}
}

func TestTheRefusalNamesTheRouteNotTheValuesInThePath(t *testing.T) {
	deps.Configure(deps.Deps{Upstream: shadowReject(), Standalone: true})
	t.Cleanup(deps.Reset)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPut, "/api/drafts/bot:secret-id", nil)
	deps.Proxy(w, r)
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s (%v)", w.Code, w.Body, err)
	}
	if got["route"] != "/api/drafts/{key}" || got["method"] != http.MethodPut || strings.Contains(w.Body.String(), "secret-id") {
		t.Errorf("got %v", got)
	}
}

func TestWritesThroughTheShadowAPIStayInTheShadowRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file-mode assertions; Windows uses DACLs, not mode bits")
	}
	c, h, ui := shadowAPI(t)
	snapshot := wholeTree(t, c.opts.dataDir)
	given, err := os.ReadFile(c.opts.shadowDB)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		path string
		body any
	}{
		{"/api/drafts/bot:b1", map[string]any{"text": "from the shadow"}},
		{"/api/kinds/claude/disabled", map[string]any{"disabled": true}},
		{"/api/claude-api/cap", map[string]any{"cap_usd": 12.5}},
	} {
		if code, out := daemonCall(t, h, http.MethodPut, x.path, ui, x.body); code != http.StatusOK {
			t.Fatalf("PUT %s = %d %v", x.path, code, out)
		}
	}
	if code, out := daemonCall(t, h, http.MethodPut, "/api/drafts/bot:b1", nil, map[string]any{"text": "no token"}); code != http.StatusServiceUnavailable || out["reason"] != shadowNoUpstream {
		t.Errorf("a write without the shadow token = %d %v", code, out)
	}
	var draft string
	if err := c.conn.QueryRow("SELECT text FROM composer_drafts WHERE key = 'bot:b1'").Scan(&draft); err != nil || draft != "from the shadow" {
		t.Errorf("draft in the shadow database = %q (%v)", draft, err)
	}
	if raw, err := os.ReadFile(filepath.Join(c.shadowRoot, "config.toml")); err != nil || !strings.Contains(string(raw), "total_cap_usd = 12.5") {
		t.Errorf("shadow config.toml = %s (%v)", raw, err)
	}
	if live := wholeTree(t, c.opts.dataDir); !reflect.DeepEqual(live, snapshot) {
		t.Error("the live data dir changed")
	}
	assertUntouchedDB(t, c.opts.shadowDB, given)
	if st, err := os.Stat(filepath.Join(c.shadowRoot, shadowUITokenFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("shadow ui-token: %v (%v)", st.Mode(), err)
	}
}

func refusedCore(t *testing.T, opts options) string {
	t.Helper()
	c, err := buildCoreForTest(t, opts)
	if err == nil {
		c.shutdown(nil)
		t.Error("it started")
		return ""
	}
	return err.Error()
}

func TestAShadowThatOverlapsARealDataDirDoesNotStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink fixtures for shadow isolation; symlink semantics differ on Windows")
	}
	link := func(t *testing.T, target, at string) {
		t.Helper()
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
	}
	for name, arrange := range map[string]func(t *testing.T, root, live string, o *options){
		"the default data dir": func(t *testing.T, root, _ string, _ *options) {
			t.Setenv("HOME", root)
		},
		"the default data dir through a link": func(t *testing.T, root, _ string, _ *options) {
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, ".config"), 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, root, filepath.Join(home, ".config", "agents-manager"))
			t.Setenv("HOME", home)
		},
		"AM_DATA_DIR itself":       func(t *testing.T, root, _ string, _ *options) { t.Setenv("AM_DATA_DIR", root) },
		"AM_DATA_DIR above it":     func(t *testing.T, root, _ string, _ *options) { t.Setenv("AM_DATA_DIR", filepath.Dir(root)) },
		"AM_DATA_DIR not made yet": func(t *testing.T, root, _ string, _ *options) { t.Setenv("AM_DATA_DIR", filepath.Join(root, "a", "b")) },
		"AM_DATA_DIR through a link": func(t *testing.T, root, _ string, _ *options) {
			at := filepath.Join(t.TempDir(), "alias")
			link(t, root, at)
			t.Setenv("AM_DATA_DIR", filepath.Join(at, "not-yet"))
		},
		"AM_DATA_DIR linked to a folder inside it": func(t *testing.T, root, _ string, _ *options) {
			inside, at := filepath.Join(root, "inside"), filepath.Join(t.TempDir(), "alias")
			if err := os.Mkdir(inside, 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, inside, at)
			t.Setenv("AM_DATA_DIR", at)
		},
		"the live data dir": func(_ *testing.T, _, live string, o *options) { o.shadowDB = filepath.Join(live, db.FileName) },
		"a folder linked to the live one": func(t *testing.T, root, live string, _ *options) {
			link(t, live, filepath.Join(root, "agm"))
		},
		"a file linked to a live one": func(t *testing.T, root, live string, _ *options) {
			link(t, db.Path(live), filepath.Join(root, "config.toml"))
		},
		"a relative link": func(t *testing.T, root, live string, _ *options) {
			rel, err := filepath.Rel(root, live)
			if err != nil {
				t.Fatal(err)
			}
			link(t, rel, filepath.Join(root, "agm"))
		},
		"a deep link to a live file not made yet": func(t *testing.T, root, live string, _ *options) {
			if err := os.MkdirAll(filepath.Join(root, "x", "y"), 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, filepath.Join(live, "ui-token"), filepath.Join(root, "x", "y", "z"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			opts := shadowOptions(t)
			opts.serveAPI = true
			root := filepath.Dir(opts.shadowDB)
			arrange(t, root, opts.dataDir, &opts)
			before := wholeTree(t, opts.dataDir)
			mine := wholeTree(t, root)
			if why := refusedCore(t, opts); !strings.Contains(why, "正式資料目錄") {
				t.Errorf("refused for another reason: %s", why)
			}
			if !reflect.DeepEqual(wholeTree(t, opts.dataDir), before) || !reflect.DeepEqual(wholeTree(t, root), mine) {
				t.Error("the refused start left something behind")
			}
		})
	}
	opts := shadowOptions(t)
	opts.serveAPI = true
	link(t, t.TempDir(), filepath.Join(filepath.Dir(opts.shadowDB), "harmless"))
	t.Setenv("AM_DATA_DIR", filepath.Join(filepath.Dir(filepath.Dir(opts.shadowDB)), "not-made-yet"))
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatalf("a shadow of its own: %v", err)
	}
	c.shutdown(nil)
}

func TestTheShadowTokenIsAFileOfItsOwn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file-mode assertions; Windows uses DACLs, not mode bits")
	}
	for name, c := range map[string]struct {
		arrange func(t *testing.T, at string)
		ok      bool
	}{
		"already there": {func(t *testing.T, at string) { writeToken(t, at, " kept \n") }, true},
		"empty":         {func(t *testing.T, at string) { writeToken(t, at, "\n") }, false},
		"a link outside": {func(t *testing.T, at string) {
			other := filepath.Join(t.TempDir(), "token")
			writeToken(t, other, "other")
			if err := os.Symlink(other, at); err != nil {
				t.Fatal(err)
			}
		}, false},
		"a link inside": {func(t *testing.T, at string) {
			writeToken(t, filepath.Join(filepath.Dir(at), "other"), "other")
			if err := os.Symlink("other", at); err != nil {
				t.Fatal(err)
			}
		}, false},
		"shared with another file": {func(t *testing.T, at string) {
			other := filepath.Join(t.TempDir(), "token")
			writeToken(t, other, "other")
			if err := os.Link(other, at); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			opts := shadowOptions(t)
			opts.serveAPI = true
			at := filepath.Join(filepath.Dir(opts.shadowDB), shadowUITokenFile)
			c.arrange(t, at)
			if !c.ok {
				if why := refusedCore(t, opts); !strings.Contains(why, "UI token") {
					t.Errorf("refused for another reason: %s", why)
				}
				return
			}
			core, err := buildCoreForTest(t, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer core.shutdown(nil)
			if got, err := deps.Current().UIToken.Current(); err != nil || got != "kept" {
				t.Errorf("token = %q (%v)", got, err)
			}
			if st, err := os.Stat(at); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("mode = %v (%v), want it closed to others", st.Mode(), err)
			}
		})
	}
}

func writeToken(t *testing.T, at, text string) {
	t.Helper()
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPathsOutsideTheAPIAreAnsweredWithoutAnUpstream(t *testing.T) {
	_, h, ui := shadowAPI(t)
	for _, c := range []struct {
		method, path string
		status       int
		what         any
	}{
		{http.MethodGet, "/api/nothing/here", http.StatusNotFound, "not_found"},
		{http.MethodPost, "/x/../api/bots", http.StatusNotFound, "not_found"},
		{http.MethodPost, "/elsewhere", http.StatusMethodNotAllowed, nil},
		{http.MethodGet, "/build-slots/x", http.StatusServiceUnavailable, "unavailable"},
	} {
		if code, got := daemonCall(t, h, c.method, c.path, ui, nil); code != c.status || got["error"] != c.what {
			t.Errorf("%s %s = %d %v, want %d %v", c.method, c.path, code, got, c.status, c.what)
		}
	}
}

func TestAStoppedShadowLetsGoOfEverythingTheHandlersUse(t *testing.T) {
	c, h, ui := shadowAPI(t)
	if deps.Current() == nil || !deps.CanEmit() || liveWS.Load() == nil {
		t.Fatalf("the shadow API is not open: deps=%v emit=%v ws=%v", deps.Current() != nil, deps.CanEmit(), liveWS.Load() != nil)
	}
	c.shutdown(nil)
	if deps.Current() != nil || deps.CanEmit() || liveWS.Load() != nil {
		t.Errorf("still held: deps=%v emit=%v ws=%v", deps.Current() != nil, deps.CanEmit(), liveWS.Load() != nil)
	}
	if code, out := daemonCall(t, h, http.MethodPut, "/api/drafts/bot:b1", ui, map[string]any{"text": "late"}); code != http.StatusServiceUnavailable {
		t.Errorf("a write after the stop = %d %v", code, out)
	}
}
