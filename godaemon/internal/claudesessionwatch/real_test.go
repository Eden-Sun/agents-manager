package claudesessionwatch

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func realWith(out string, err error, scripts *[]string) Real {
	return Real{
		Exec: func(_ context.Context, _, script string) (string, error) {
			*scripts = append(*scripts, script)
			return out, err
		},
		ClaudeIdentities: func(context.Context, string) []string { return []string{"cc0", "cc1", "broken"} },
		ConfigDir: func(_ context.Context, _, identity string) (string, error) {
			if identity == "broken" {
				return "", errors.New("no such identity")
			}
			if identity == "cc1" {
				return "/home/u/.claude-cc1", nil
			}
			return "/home/u/.claude", nil
		},
	}
}

func TestConfigDirsGroupIdentitiesThatShareADirectory(t *testing.T) {
	t.Parallel()
	var scripts []string
	got := realWith("", nil, &scripts).ConfigDirs(context.Background(), "local")
	want := []ConfigDir{
		{Identities: []string{"", "cc0"}, Dir: "/home/u/.claude"},
		{Identities: []string{"cc1"}, Dir: "/home/u/.claude-cc1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("config dirs = %+v", got)
	}
}

func TestReadSettingsTellsFoundMissingFileAndMissingDirectoryApart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var scripts []string
	text, err := realWith("AM_FOUND\n{\"a\":1}\nrest", nil, &scripts).ReadSettings(ctx, "local", "/home/u/it's/")
	if err != nil || text == nil || *text != "{\"a\":1}\nrest" {
		t.Fatalf("found = %v, %v", text, err)
	}
	wantScript := `if [ ! -d '/home/u/it'\''s' ]; then echo AM_NODIR; elif [ -f '/home/u/it'\''s'/settings.json ]; then echo AM_FOUND; cat '/home/u/it'\''s'/settings.json; else echo AM_NONE; fi`
	if scripts[0] != wantScript {
		t.Fatalf("read script = %s", scripts[0])
	}
	if text, err := realWith("AM_NONE\n", nil, &scripts).ReadSettings(ctx, "local", "/d"); err != nil || text != nil {
		t.Fatalf("a missing file is nil without an error, got %v, %v", text, err)
	}
	if _, err := realWith("AM_NODIR\n", nil, &scripts).ReadSettings(ctx, "local", "/d"); err == nil || err.Error() != "目錄不存在" {
		t.Fatalf("a missing directory is an error, got %v", err)
	}
	if _, err := realWith(strings.Repeat("字", 200), nil, &scripts).ReadSettings(ctx, "local", "/d"); err == nil || err.Error() != "讀 settings.json 的輸出不認得："+strings.Repeat("字", 80) {
		t.Fatalf("unknown output is quoted up to 80 characters, got %v", err)
	}
	if _, err := realWith("", errors.New("逾時"), &scripts).ReadSettings(ctx, "local", "/d"); err == nil || err.Error() != "逾時" {
		t.Fatalf("an exec failure is passed on, got %v", err)
	}
}

func TestInstallBacksUpOnceAndReportsMissingHerdrOrAFailedBackup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var scripts []string
	if err := realWith("installed\n", nil, &scripts).Install(ctx, "local", "/home/u/.claude-cc1/"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`command -v herdr`,
		"\n[ -n \"$p\" ] || { echo 'AM_NO_HERDR'; exit 0; }\n",
		"d='/home/u/.claude-cc1'; [ -d \"$d\" ] || { echo 'config 目錄不存在'; exit 3; }\n",
		"[ ! -f \"$d/settings.json\" ] || [ -e \"$d/settings.json.am-bak-herdr\" ] || cp -p \"$d/settings.json\" \"$d/settings.json.am-bak-herdr\" || { echo '備份 settings.json 失敗，未安裝'; exit 4; }\n",
		"CLAUDE_CONFIG_DIR=\"$d\" \"$p\" integration install claude 2>&1\n",
	} {
		if !strings.Contains(scripts[0], want) {
			t.Errorf("install script lacks %q\n%s", want, scripts[0])
		}
	}
	src := rustSource(t)
	for _, want := range []string{
		`"d={d}; [ -d \"$d\" ] || {{ echo 'config 目錄不存在'; exit 3; }}\n\`,
		`[ ! -f \"$d/settings.json\" ] || [ -e \"$d/settings.json.am-bak-herdr\" ] || cp -p \"$d/settings.json\" \"$d/settings.json.am-bak-herdr\" || {{ echo '備份 settings.json 失敗，未安裝'; exit 4; }}\n\`,
		`CLAUDE_CONFIG_DIR=\"$d\" \"$p\" integration install claude 2>&1"`,
		`"{}\n[ -n \"$p\" ] || {{ echo 'AM_NO_HERDR'; exit 0; }}\n{inner}\n", crate::tools::login_abs_sh("herdr")`,
		`"if [ ! -d {d} ]; then echo AM_NODIR; elif [ -f {d}/settings.json ]; then echo AM_FOUND; cat {d}/settings.json; else echo AM_NONE; fi"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the Rust script changed, update the Go one: %s", want)
		}
	}
	if err := realWith("  AM_NO_HERDR \n", nil, &scripts).Install(ctx, "local", "/d"); err == nil || err.Error() != "這台找不到 herdr" {
		t.Fatalf("missing herdr = %v", err)
	}
	long := "備份 settings.json 失敗，未安裝" + strings.Repeat("x", 400)
	if err := realWith("\n"+long+"\n", nil, &scripts).Install(ctx, "local", "/d"); err == nil || len([]rune(err.Error())) != 300 || !strings.HasPrefix(err.Error(), "備份") {
		t.Fatalf("a failed backup is reported, trimmed to 300 characters, got %v", err)
	}
	if err := realWith("config 目錄不存在\n", nil, &scripts).Install(ctx, "local", "/d"); err == nil || err.Error() != "config 目錄不存在" {
		t.Fatalf("missing dir = %v", err)
	}
	if err := realWith("", errors.New("ssh down"), &scripts).Install(ctx, "local", "/d"); err == nil {
		t.Fatal("an exec failure must fail the install")
	}
}

func TestCutoffIsMillisecondUTCThreeMinutesBack(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 30, 14, 3, 0, 123_456_789, time.FixedZone("tpe", 8*3600))
	if got := Cutoff(at); got != "2026-10-30T06:00:00.123Z" {
		t.Fatalf("cutoff = %s", got)
	}
}

func TestWatcherWaitsForTheFirstDelayThenSweepsUntilItsContextEnds(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, runsSeed)
	if _, err := NewWatcher(store, nil, nil, nil); err == nil {
		t.Fatal("a watcher without its dependencies must be refused")
	}
	var mu sync.Mutex
	rounds := 0
	f := macBuilderLike(false, false)
	w, err := NewWatcher(store, f, func(context.Context) []Host {
		mu.Lock()
		rounds++
		mu.Unlock()
		return macBuilderUp
	}, func() time.Time { return time.Date(2026, 10, 30, 6, 8, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	if w.first != FirstSweep || w.every != Sweep {
		t.Fatalf("periods = %v, %v", w.first, w.every)
	}
	w.first, w.every = 20*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := rounds
		mu.Unlock()
		if n == 1 && len(alerts(t, store)) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the first sweep never finished: rounds=%d", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher must stop with its context")
	}
	mu.Lock()
	defer mu.Unlock()
	if rounds != 1 {
		t.Fatalf("only the first sweep may have run, got %d", rounds)
	}
}
