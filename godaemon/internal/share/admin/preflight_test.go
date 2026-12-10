package admin

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestClaudeVersionsCompareSegmentBySegment(t *testing.T) {
	if v, ok := ParseClaudeVersion("2.1.288 (Claude Code)\n"); !ok || v != "2.1.288" {
		t.Fatal(v)
	}
	if _, ok := ParseClaudeVersion("NOCLAUDE"); ok {
		t.Fatal("NOCLAUDE is not a version")
	}
	for _, c := range []struct {
		f, m string
		want bool
	}{{"2.1.288", "2.1.288", true}, {"2.1.289", "2.1.288", true}, {"2.10.0", "2.9.9", true}, {"2.1.287", "2.1.288", false}, {"", "2.1.288", false}, {"abc", "2.1.288", false}, {"2.1", "2.1.0", true}} {
		if got := VersionAtLeast(c.f, c.m); got != c.want {
			t.Errorf("%s >= %s: %v", c.f, c.m, got)
		}
	}
}

type preflightHost struct {
	conn *FencedConn
	tr   *scriptedTransport
	mu   *sync.Mutex
	ver  *string
	man  *string
	err  *error
}

func newPreflightHost(t *testing.T, host, version, managed string, managedErr error) preflightHost {
	scratch := t.TempDir()
	conn, _, _, sh := newTestConn(scratch, host)
	mu := &sync.Mutex{}
	v, m, e := version, managed, managedErr
	tr := &scriptedTransport{inner: sh}
	tr.override = versionOverride(&v, &m, &e, mu)
	conn.IO = tr
	return preflightHost{conn: conn, tr: tr, mu: mu, ver: &v, man: &m, err: &e}
}

func TestPreflightDoesNotReadClaudeVersionFromABanner(t *testing.T) {
	h := newPreflightHost(t, "rs2-banner", "Ubuntu 22.04 LTS\n1.0.5 (Claude Code)\n", "AM_MS=NONE\n", nil)
	var old *ClaudeTooOldError
	if err := PreflightRestricted(bg, h.conn, "2.1.288"); !errors.As(err, &old) || !strings.Contains(old.Why, "多行") {
		t.Fatalf("got %v", err)
	}
}

func TestPreflightRefusesWhenTheManagedSettingsAnswerIsMissing(t *testing.T) {
	for tag, c := range map[string]struct {
		out string
		err error
	}{"empty": {"", nil}, "motd": {"Welcome to the host\n", nil}, "cut": {"AM_MS=", nil}, "ssh-failed": {"", errors.New("ssh: connect timed out")}} {
		h := newPreflightHost(t, "rs2-"+tag, "2.1.288 (Claude Code)\n", c.out, c.err)
		if err := PreflightRestricted(bg, h.conn, "2.1.288"); err == nil {
			t.Fatalf("%s: managed settings without a clear answer must refuse", tag)
		}
	}
}

func TestPreflightOutcomes(t *testing.T) {
	cases := []struct {
		ver, managed string
		check        func(error) bool
	}{
		{"2.1.287 (Claude Code)\n", "AM_MS=NONE\n", func(e error) bool { var o *ClaudeTooOldError; return errors.As(e, &o) && o.Found == "2.1.287" }},
		{"NOCLAUDE", "AM_MS=NONE\n", func(e error) bool {
			var o *ClaudeTooOldError
			return errors.As(e, &o) && o.Why == "遠端找不到 claude"
		}},
		{"", "AM_MS=NONE\n", func(e error) bool { var o *ClaudeTooOldError; return errors.As(e, &o) && o.Why == "輸出是空的" }},
		{"garbage\n", "AM_MS=NONE\n", func(e error) bool {
			var o *ClaudeTooOldError
			return errors.As(e, &o) && o.Why == "輸出不是版本號"
		}},
		{"2.1.288 (Claude Code)\n", "AM_MS=FOUND\n", func(e error) bool { return errors.Is(e, ErrManagedSettings) }},
		{"2.1.288 (Claude Code)\n", "AM_MS=NONE\n", func(e error) bool { return e == nil }},
	}
	for i, c := range cases {
		h := newPreflightHost(t, "pf", c.ver, c.managed, nil)
		if err := PreflightRestricted(bg, h.conn, "2.1.288"); !c.check(err) {
			t.Errorf("case %d: %v", i, err)
		}
	}
	h := newPreflightHost(t, "pf-down", "2.1.288", "AM_MS=NONE\n", nil)
	h.conn.Info.(*fakeInfo).connected.Store(false)
	if err := PreflightRestricted(bg, h.conn, "2.1.288"); !errors.Is(err, ErrPreflightUnreachable) || len(h.tr.Sent()) != 0 {
		t.Fatalf("disconnected: %v sent=%d", err, len(h.tr.Sent()))
	}
}

func TestPreflightVersionScriptCarriesTheRemotePath(t *testing.T) {
	h := newPreflightHost(t, "pf-path", "2.1.288 (Claude Code)\n", "AM_MS=NONE\n", nil)
	h.conn.Info.(*fakeInfo).remotePath = "$HOME/.local/bin"
	if err := PreflightRestricted(bg, h.conn, "2.1.288"); err != nil {
		t.Fatal(err)
	}
	sent := h.tr.Sent()
	if len(sent) != 2 || !strings.HasPrefix(sent[0], `export PATH="$HOME"'/.local/bin':"$PATH"`) || strings.Contains(sent[1], "export PATH") {
		t.Fatalf("%q", sent)
	}
}
