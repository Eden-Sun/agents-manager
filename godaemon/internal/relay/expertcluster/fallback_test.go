package expertcluster

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func claudeGPTCritical() qm.Quota {
	q := critical()
	q.ClaudeGPTFiveHour, q.FiveHour = q.FiveHour, nil
	return q
}

func (e *env) agyClaudeBot(name, model string) string {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, model, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES (?,?,?,'agy',?,'[]',0,1,'tok','user',?)", id, e.pid, name, model, db.Now())
	e.fakeRun(id)
	return id
}

func (e *env) cc0Bot(name, model, effort string) string {
	e.t.Helper()
	id := e.claudeBot(name)
	e.exec("UPDATE bots SET model=?, effort=? WHERE id=?", model, effort, id)
	e.fakeRun(id)
	return id
}

func TestAgyClaudeFallbackRedirectsOnlyWhenTheClaudePoolIsExhausted(t *testing.T) {
	e := newEnv(t)
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	e.cc0Bot("opus-high", "claude-opus-5-5", "high")
	e.cc0Bot("sonnet-low", "claude-sonnet-5-5", "low")
	want := e.cc0Bot("sonnet-high", "claude-sonnet-5-5", "high")
	other := e.cc0Bot("sonnet-high-cc1", "claude-sonnet-5-5", "high")
	e.exec("UPDATE bots SET identity='cc1' WHERE id=?", other)

	if got, err := e.deps.AgyClaudeFallback(e.ctx, agy); err != nil || got != nil {
		t.Fatalf("not exhausted must not redirect: %+v %v", got, err)
	}
	e.quotas.set(qm.QuotaKey("local", "agy"), critical())
	if got, _ := e.deps.AgyClaudeFallback(e.ctx, agy); got != nil {
		t.Fatalf("an exhausted Gemini pool does not affect a Claude model: %+v", got)
	}
	e.quotas.set(qm.QuotaKey("local", "agy"), claudeGPTCritical())
	got, err := e.deps.AgyClaudeFallback(e.ctx, agy)
	if err != nil || got == nil || got.To != want || !strings.Contains(got.Reason, "idle") {
		t.Fatalf("exhausted Claude pool must go to the idle cc0 sonnet/high bot %s: %+v %v", want, got, err)
	}
	e.status(want, "working")
	if got, _ := e.deps.AgyClaudeFallback(e.ctx, agy); got == nil || got.To != want || !strings.Contains(got.Reason, "queued") {
		t.Fatalf("a busy match is still the queue target: %+v", got)
	}
	e.quotas.set(qm.QuotaKey("local", "claude"), critical())
	if got, _ := e.deps.AgyClaudeFallback(e.ctx, agy); got == nil || got.To != "" || !strings.Contains(got.Reason, "no running cc0") {
		t.Fatalf("an exhausted cc0 bot is not a fallback: %+v", got)
	}
}

func TestAgyClaudeFallbackReportsWhyWhenNoCC0BotMatches(t *testing.T) {
	e := newEnv(t)
	agy := e.agyClaudeBot("agy-opus", "claude-opus-5-5-medium")
	e.cc0Bot("sonnet-medium", "claude-sonnet-5-5", "medium")
	e.quotas.set(qm.QuotaKey("local", "agy"), claudeGPTCritical())
	got, err := e.deps.AgyClaudeFallback(e.ctx, agy)
	if err != nil || got == nil || got.To != "" || !strings.Contains(got.Reason, "opus/medium") {
		t.Fatalf("got %+v %v", got, err)
	}
	gemini := e.agyClaudeBot("agy-gemini", "gemini-helium-high")
	if got, _ := e.deps.AgyClaudeFallback(e.ctx, gemini); got != nil {
		t.Fatalf("gemini agy bots never fall back: %+v", got)
	}
}
