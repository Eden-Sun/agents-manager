package baseline

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	fableRow  = `{"limits":[{"percent":12,"scope":{"model":{"display_name":"Fable"}}}]}`
	noRow     = `{"limits":[]}`
	planMax   = `{"account":{"has_claude_max":true},"organization":{"organization_type":"claude_max"}}`
	planUltra = `{"account":{"has_claude_max":false},"organization":{"plan_display_name":"Ultra"}}`
	planPro   = `{"account":{"has_claude_max":false},"organization":{"organization_type":"claude_pro","plan_display_name":"Pro"}}`
)

type statusBox struct {
	t    *testing.T
	home string
}

func newStatusBox(t *testing.T) *statusBox {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX shell script")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	b := &statusBox{t: t, home: t.TempDir()}
	b.put("line.sh", templateStatusline)
	b.put("bin/curl", `#!/bin/sh
for a in "$@"; do case "$a" in "Authorization: Bearer "*) token=${a#Authorization: Bearer } ;; https://*) url=$a ;; esac; done
echo "${url##*/} $token" >> "$HOME/curl.log"
cat "$HOME/${url##*/}.json" 2>/dev/null
case "$url" in */usage) printf '\n%s' "$(cat "$HOME/code" 2>/dev/null || echo 200)" ;; esac
`)
	b.put(".claude/x", "")
	return b
}

func (b *statusBox) put(name, text string) {
	b.t.Helper()
	p := filepath.Join(b.home, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

func (b *statusBox) keychain(own, other string) {
	b.put("bin/security", `#!/bin/sh
echo call >> "$HOME/security.log"
case " $* " in *" -a tester "*) f=own ;; *) f=other ;; esac
[ -s "$HOME/$f" ] || exit 44
grep -q locked "$HOME/$f" && exit 36
cat "$HOME/$f"
`)
	b.put("own", own)
	b.put("other", other)
}

func (b *statusBox) run() string {
	b.t.Helper()
	c := exec.Command("/bin/sh", filepath.Join(b.home, "line.sh"))
	c.Env = []string{"HOME=" + b.home, "USER=tester", "PATH=" + filepath.Join(b.home, "bin") + ":" + os.Getenv("PATH")}
	c.Stdin = strings.NewReader(`{"model":{"id":"m"}}`)
	out, err := c.Output()
	if err != nil {
		b.t.Fatal(err)
	}
	return string(out)
}

func (b *statusBox) lines(name string) []string {
	data, _ := os.ReadFile(filepath.Join(b.home, name))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (b *statusBox) backoff() int64 {
	b.t.Helper()
	until, err := strconv.ParseInt(b.lines(".claude/.statusline-fable-usage-backoff")[0], 10, 64)
	if err != nil {
		b.t.Fatal(err)
	}
	return until - time.Now().Unix()
}

func creds(token string, expires time.Time) string {
	return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"expiresAt":%d},"mcpOAuth":{}}`, token, expires.UnixMilli())
}

func near(got, want int64) bool { return got > want-60 && got <= want }

func TestStatusLineFindsTheLiveToken(t *testing.T) {
	live, past := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	empty := `{"claudeAiOauth":{"accessToken":"","expiresAt":0}}`
	for name, c := range map[string]struct{ own, other, file, want string }{
		"a leftover entry of another account is passed over": {creds("own", live), empty, empty, "own"},
		"an expired file does not hide the keychain":         {creds("own", live), "", creds("file", past), "own"},
		"only an entry of another account":                   {"", creds("other", live), empty, "other"},
		"an expired keychain entry does not hide the file":   {creds("own", past), creds("other", past), creds("file", live), "file"},
		"a locked keychain does not hide the file":           {"locked", "locked", creds("file", live), "file"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newStatusBox(t)
			b.keychain(c.own, c.other)
			b.put(".claude/.credentials.json", c.file)
			b.put("usage.json", fableRow)
			for range 3 {
				if out := b.run(); !strings.HasSuffix(out, " | F5 left 88%") {
					t.Fatal(out)
				}
			}
			if got := b.lines("curl.log"); len(got) != 1 || got[0] != "usage "+c.want {
				t.Fatal(got)
			}
		})
	}
}

func TestStatusLineWithoutATokenAsksOnceAMinute(t *testing.T) {
	for name, own := range map[string]string{"locked": "locked", "expired": creds("own", time.Now().Add(-time.Hour)), "logged out": ""} {
		t.Run(name, func(t *testing.T) {
			b := newStatusBox(t)
			b.keychain(own, "")
			b.put(".claude/.credentials.json", creds("file", time.Now().Add(-time.Hour)))
			b.run()
			first := len(b.lines("security.log"))
			for range 3 {
				if out := b.run(); strings.Contains(out, "F5") {
					t.Fatal(out)
				}
			}
			if again := len(b.lines("security.log")); again != first || b.lines("curl.log")[0] != "" || !near(b.backoff(), 60) {
				t.Fatal(first, again, b.lines("curl.log"), b.backoff())
			}
			if own == "locked" && first != 1 {
				t.Fatalf("a locked keychain was asked %d times", first)
			}
		})
	}
}

func TestStatusLineAsksAgainByPlan(t *testing.T) {
	for name, c := range map[string]struct {
		usage, code, plan string
		wait              int64
		calls             int
	}{
		"max":               {noRow, "200", planMax, 600, 2},
		"ultra":             {noRow, "200", planUltra, 600, 2},
		"another plan":      {noRow, "200", planPro, 86400, 2},
		"an unknown plan":   {noRow, "200", `{}`, 600, 2},
		"the token expired": {`{"error":{}}`, "401", planMax, 60, 1},
	} {
		t.Run(name, func(t *testing.T) {
			b := newStatusBox(t)
			b.keychain(creds("own", time.Now().Add(time.Hour)), "")
			b.put("usage.json", c.usage)
			b.put("code", c.code)
			b.put("profile.json", c.plan)
			for range 3 {
				b.run()
			}
			if got := b.lines("curl.log"); len(got) != c.calls || !near(b.backoff(), c.wait) {
				t.Fatal(got, b.backoff())
			}
		})
	}
	b := newStatusBox(t)
	b.keychain(creds("own", time.Now().Add(time.Hour)), "")
	b.put("usage.json", fableRow)
	b.put("profile.json", planPro)
	if out := b.run(); !strings.HasSuffix(out, "F5 left 88%") {
		t.Fatal(out)
	}
}
