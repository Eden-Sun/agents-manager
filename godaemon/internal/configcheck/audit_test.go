package configcheck

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func parse(t *testing.T, text string) config.Config {
	t.Helper()
	c, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDiffNamesRemovedAndAddedBotsByID(t *testing.T) {
	before := parse(t, "[[projects]]\nid='p1'\npath='/tmp'\nlabel='one'\n[[projects.bots]]\nid='b1'\nname='build'\nkind='claude'\n[[projects.bots]]\nid='b2'\nname='triage'\nkind='claude'\n")
	after := parse(t, "[[projects]]\nid='p1'\npath='/tmp'\nlabel='one'\n[[projects.bots]]\nid='b2'\nname='triage'\nkind='claude'\n[[projects.bots]]\nid='b3'\nname='new'\nkind='codex'\n")
	d := ConfigDiff(before, after)
	if d.BotsBefore != 2 || d.BotsAfter != 2 {
		t.Fatalf("%+v", d)
	}
	if !reflect.DeepEqual(d.RemovedBots, []string{"b1(build)"}) || !reflect.DeepEqual(d.AddedBots, []string{"b3(new)"}) {
		t.Fatalf("%+v", d)
	}
	if len(d.RemovedProjects) != 0 || len(d.AddedProjects) != 0 {
		t.Fatalf("%+v", d)
	}
	rows := ConfigDiff(parse(t, "[[projects]]\npath='/a'\nlabel='x'\n[[projects.bots]]\nname='w'\nkind='claude'\n"), config.DefaultConfig())
	if !reflect.DeepEqual(rows.RemovedBots, []string{"?w(w)"}) || !reflect.DeepEqual(rows.RemovedProjects, []string{"?/a(x)"}) {
		t.Fatalf("%+v", rows)
	}
}

func TestASelfReportedCallerNeverFillsTheVerifiedBotSlot(t *testing.T) {
	r := httptest.NewRequest("DELETE", "/api/bots/b1", nil)
	r.RemoteAddr = ""
	r.Header.Set("X-AM-Caller", "agm")
	r.Header.Set("User-Agent", "curl/8")
	line := DescribeRequest(r, nil, nil)
	if !strings.Contains(line, "caller_self_reported=agm") || !strings.Contains(line, " bot=-") || strings.Contains(line, " caller=agm") {
		t.Fatal(line)
	}
	bot := "01M3(build)"
	line = DescribeRequest(r, &bot, nil)
	if !strings.Contains(line, "bot=01M3(build)") || !strings.Contains(line, "caller_self_reported=agm") {
		t.Fatal(line)
	}
}

func TestARequestWithoutTheHeadersRecordsDashes(t *testing.T) {
	r := httptest.NewRequest("DELETE", "/api/bots/b1", nil)
	r.RemoteAddr = ""
	line := DescribeRequest(r, nil, nil)
	if !strings.HasPrefix(line, "DELETE /api/bots/b1 peer=-") || !strings.Contains(line, "bot=- service=- caller_self_reported=-") {
		t.Fatal(line)
	}
	r.Header.Set("User-Agent", "a\x01b")
	r.Header.Set("Origin", strings.Repeat("o", 200))
	line = DescribeRequest(r, nil, nil)
	if !strings.Contains(line, " ua=- ") || !strings.Contains(line, " origin="+strings.Repeat("o", 160)+" ") {
		t.Fatal(line)
	}
}

func TestHTTPCallerIsDashOutsideARequestAndTheRequestInsideOne(t *testing.T) {
	if HTTPCaller(context.Background()) != "-" {
		t.Fatal("outside")
	}
	ctx := WithHTTPCaller(context.Background(), "DELETE /api/bots/x peer=1.2.3.4:5")
	if HTTPCaller(ctx) != "DELETE /api/bots/x peer=1.2.3.4:5" {
		t.Fatal("inside")
	}
}

func botsText(ids ...string) string {
	s := "[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\n"
	for _, id := range ids {
		s += "\n[[projects.bots]]\nid = '" + id + "'\nname = '" + id + "'\nkind = 'claude'\n"
	}
	return s
}

func TestExternalRewritesAndOwnWritesAreBothLogged(t *testing.T) {
	path := t.TempDir() + "/config.toml"
	if err := os.WriteFile(path, []byte(botsText("b1", "b2", "b3")), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	s.SetHooks(Hooks{Log: slog.New(slog.NewTextHandler(&buf, nil)), FS: localfs.New()})
	if err := os.WriteFile(path, []byte(botsText("b1", "b3")), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := WithHTTPCaller(context.Background(), "PATCH /api/server peer=1.2.3.4:5")
	if err := s.Update(ctx, func(c *config.Config) error {
		c.Server.HerdrSession = "renamed"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var external, written string
	for _, l := range strings.Split(buf.String(), "\n") {
		switch {
		case strings.Contains(l, "config.toml changed outside this daemon"):
			external = l
		case strings.Contains(l, "config.toml written"):
			written = l
		}
	}
	for _, want := range []string{"level=WARN", "b2(b2)", "bots_before=3", "bots_after=2", "http=\"PATCH /api/server peer=1.2.3.4:5\""} {
		if !strings.Contains(external, want) {
			t.Fatalf("external missing %q: %s", want, external)
		}
	}
	for _, want := range []string{"level=INFO", "bots_after=2", "size=", "mtime=20"} {
		if !strings.Contains(written, want) {
			t.Fatalf("written missing %q: %s", want, written)
		}
	}
}

func TestRefererAuditKeepsOnlyAnHTTPOrigin(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"https://fake-user:fake-pass@example.test:8443/p/fake-secret?code=fake-code#fake-fragment", "https://example.test:8443"},
		{"http://[::1]:8080/fake-secret", "http://[::1]:8080"},
		{"https://EXAMPLE.test:443/fake-secret", "https://example.test"},
		{"/fake-secret?code=fake-code", "-"},
		{"https://example.test:bad/fake-secret", "-"},
		{"javascript:fake-secret", "-"},
	} {
		if got := refererOrigin(tc.input); got != tc.want {
			t.Errorf("origin = %q, want %q", got, tc.want)
		}
	}
}
