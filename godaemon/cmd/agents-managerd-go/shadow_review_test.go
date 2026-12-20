package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestShadowRejectsConfiguredDataDirectoryOverlap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink fixtures (resolved-parent case) and home-layout assumptions")
	}
	for _, mode := range []string{"absolute", "relative", "home", "home itself", "resolved parent"} {
		t.Run(mode, func(t *testing.T) {
			isolateShadowTestEnv(t)
			opts := shadowOptions(t)
			opts.port = 18781
			root := filepath.Dir(opts.shadowDB)
			value := root
			switch mode {
			case "relative":
				var err error
				value, err = filepath.Rel(opts.dataDir, root)
				if err != nil {
					t.Fatal(err)
				}
			case "home":
				t.Setenv("HOME", filepath.Dir(root))
				value = "~/" + filepath.Base(root)
			case "home itself":
				t.Setenv("HOME", filepath.Dir(root))
				value = "~"
			case "resolved parent":
				inside := filepath.Join(root, "subdir")
				if err := os.Mkdir(inside, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(inside, filepath.Join(opts.dataDir, "fixture-alias")); err != nil {
					t.Fatal(err)
				}
				value = "fixture-alias/.."
			}
			settings := filepath.Join(opts.dataDir, "config.toml")
			writeToken(t, settings, "[server]\ndata_dir = "+strconv.Quote(" "+value+" ")+"\n")
			before := wholeTree(t, root)
			if err := refusedCore(t, opts); !strings.Contains(err, "影子根目錄") || !strings.Contains(err, "正式資料目錄") {
				t.Fatalf("expected startup to reject the configured directory overlap, got %q", err)
			}
			if !reflect.DeepEqual(before, wholeTree(t, root)) {
				t.Fatal("rejected startup changed the fixture")
			}
		})
	}
}

func TestShadowNativeResumeLeavesRewindAnchorUnwritten(t *testing.T) {
	isolateShadowTestEnv(t)
	c := shadowCore(t, func(o *options) { o.port = 18781 })
	path := filepath.Join(c.shadowRoot, "fixture-transcript.jsonl")
	const original = "{}\n"
	writeToken(t, path, original)
	if _, err := c.conn.Exec(`INSERT INTO rewind_anchors
		(session_id, bot_id, transcript_path, transcript_len, created_at)
		VALUES ('fixture-session', 'fixture-bot', ?, ?, '2026-01-01T00:00:00Z')`, path, len(original)); err != nil {
		t.Fatal(err)
	}

	c.lcRun.peers.StartTranscripts().RewindAnchor(t.Context(), "fixture-session")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original || c.deny.CallsFor(shadowAnchorWrite) != 1 {
		t.Fatal("shadow resume must refuse to write the rewind anchor")
	}
}

func TestShadowRejectsSharedFilesInConfiguredDataDirectory(t *testing.T) {
	for _, kind := range []struct {
		name string
		link func(string, string) error
	}{
		{"symbolic", os.Symlink},
		{"hard", os.Link},
	} {
		t.Run(kind.name, func(t *testing.T) {
			isolateShadowTestEnv(t)
			opts := shadowOptions(t)
			opts.port = 18781
			configured := t.TempDir()
			writeToken(t, filepath.Join(opts.dataDir, "config.toml"), "[server]\ndata_dir = "+strconv.Quote(configured)+"\n")
			settings := filepath.Join(configured, "config.toml")
			writeToken(t, settings, "# disposable test settings\n")
			root := filepath.Dir(opts.shadowDB)
			if err := kind.link(settings, filepath.Join(root, "fixture-copy")); err != nil {
				t.Fatal(err)
			}

			before, configuredBefore := wholeTree(t, root), wholeTree(t, configured)
			if err := refusedCore(t, opts); !strings.Contains(err, "正式資料目錄") {
				t.Fatalf("expected startup to reject shared fixtures, got %q", err)
			}
			if !reflect.DeepEqual(before, wholeTree(t, root)) || !reflect.DeepEqual(configuredBefore, wholeTree(t, configured)) {
				t.Fatal("rejected startup changed fixture files")
			}
		})
	}
}

func TestShadowRejectsDanglingSymlinksBeforeStartupWrites(t *testing.T) {
	for _, tc := range []struct {
		name   string
		link   string
		target func(*testing.T) string
	}{
		{"within shadow", "fixture-alias", func(*testing.T) string { return "missing" }},
		{"outside shadow", "service-tokens", func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "missing")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateShadowTestEnv(t)
			opts := shadowOptions(t)
			opts.serveAPI = true
			root := filepath.Dir(opts.shadowDB)
			if err := os.Symlink(tc.target(t), filepath.Join(root, tc.link)); err != nil {
				t.Fatal(err)
			}
			before := wholeTree(t, root)
			if why := refusedCore(t, opts); !strings.Contains(why, "懸空符號連結") {
				t.Fatalf("expected startup to refuse the dangling symlink, got %q", why)
			}
			if !reflect.DeepEqual(before, wholeTree(t, root)) {
				t.Fatal("rejected startup changed the fixture")
			}
		})
	}
}
