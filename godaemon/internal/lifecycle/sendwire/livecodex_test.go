package sendwire

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fixedModels map[string]map[string]any

func (f fixedModels) Get(key string) (map[string]any, bool) {
	v, ok := f[key]
	return v, ok
}

func TestEveryCodexLiveEntryRefusesAClientTheWiringDidNotBuild(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	c := codexLive{e.w}
	if _, err := c.ApplyFastDuringTurn(testCtx, nil, "pane", live.Settings{}, nil); err == nil {
		t.Fatal("apply-fast must refuse a foreign client")
	}
	if err := c.InterruptForApply(testCtx, nil, "pane"); err == nil {
		t.Fatal("interrupt must refuse a foreign client")
	}
	if err := c.SendResume(testCtx, nil, "pane"); err == nil {
		t.Fatal("resume must refuse a foreign client")
	}
	if (codexScreens{e.w}).ClosePicker(testCtx, nil, "pane") {
		t.Fatal("a foreign client cannot close a picker")
	}
	if e.typed() != 0 {
		t.Fatalf("nothing may be typed: %+v", e.herdr.CallsSnapshot())
	}
}

func TestModelDefaultEffortReadsTheListOfTheBotsHost(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	model := "gpt-6.1-sol"
	e.ext.Models = nil
	if got := (codexLive{e.w}).ModelDefaultEffort(testCtx, db.Bot{ID: "b", Model: &model}, nil); got != "" {
		t.Fatalf("no model list means no default effort, got %q", got)
	}
	e.ext.Models = fixedModels{"local/codex/": {"models": []any{map[string]any{"id": "gpt-6.1-sol", "default_effort": "Low"}}}}
	if got := (codexLive{e.w}).ModelDefaultEffort(testCtx, db.Bot{ID: "b", Model: &model}, nil); got != "low" {
		t.Fatalf("the cached list of the bot's host decides the default effort, got %q", got)
	}
}

func TestStyledReadsFallBackToPlainTextOnlyWhenANSIIsUnsupported(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	client, err := e.w.clientForRun(testCtx, e.run(t))
	if err != nil {
		t.Fatal(err)
	}
	screens := paneScreens{client}
	e.herdr.SetScreen("pane", "plain text")
	e.herdr.SetANSIScreen("pane", "\x1b[1mstyled\x1b[0m")
	if got, err := screens.ReadStyled(testCtx, "pane"); err != nil || got.Text != "\x1b[1mstyled\x1b[0m" || got.Format == "plain" {
		t.Fatalf("a styled read is used as is: %+v %v", got, err)
	}
	e.herdr.EnqueueErr("pane.read_ansi", &herdr.HerdrError{Code: "bad_request", Message: "unknown format"})
	if got, err := screens.ReadStyled(testCtx, "pane"); err != nil || got.Text != "plain text" || got.Format != "plain" {
		t.Fatalf("an unsupported format falls back to plain text: %+v %v", got, err)
	}
	boom := errors.New("pane gone")
	e.herdr.EnqueueErr("pane.read_ansi", boom)
	if got, err := screens.ReadStyled(testCtx, "pane"); !errors.Is(err, boom) || got.Text != "" {
		t.Fatalf("any other error is returned without a fallback: %+v %v", got, err)
	}
	e.herdr.EnqueueErr("pane.read_ansi", &herdr.HerdrError{Code: "bad_request", Message: "unknown format"})
	e.herdr.EnqueueErr("pane.read", boom)
	if got, err := screens.ReadStyled(testCtx, "pane"); !errors.Is(err, boom) || got.Text != "" {
		t.Fatalf("a failed plain fallback is an error: %+v %v", got, err)
	}
}

func TestBootVersionReadSkipsAMissingRunAndAStaleFenceWithoutReadingThePane(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "UPDATE bots SET kind='codex' WHERE id='b';")
	e.herdr.SetScreen("pane", ">_ OpenAI Codex (v0.200.0)\n")
	tasks := e.w.env.RT.BgTasks.(interface{ Wait() })
	e.w.SpawnBootVersionRead(testCtx, nil, "codex", "b", "missing", "pane")
	tasks.Wait()
	stale := ports.HostFence{HostID: "local", Generation: 9}
	e.w.SpawnBootVersionRead(testCtx, &stale, "codex", "b", "r", "pane")
	tasks.Wait()
	for _, c := range e.herdr.CallsSnapshot() {
		if c.Method == "pane.read" {
			t.Fatalf("neither a missing run nor a stale fence may read the pane: %+v", e.herdr.CallsSnapshot())
		}
	}
	e.herdr.EnqueueErr("pane.read", errors.New("not drawn yet"))
	start := time.Now()
	e.w.SpawnBootVersionRead(testCtx, nil, "codex", "b", "r", "pane")
	tasks.Wait()
	if took := time.Since(start); took >= bootVersionDelay {
		t.Fatalf("a fast wiring retries without the full boot delay: %v", took)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM runs WHERE id='r' AND cli_version = '0.200.0'"); n != 1 {
		t.Fatal("the boot screen version must be recorded")
	}
}

func TestAClientFromAnotherWiringIsRefusedWithoutTouchingEitherPane(t *testing.T) {
	t.Parallel()
	a, b := newEnv(t, ""), newEnv(t, "")
	foreign, err := b.w.clientForRun(testCtx, b.run(t))
	if err != nil {
		t.Fatal(err)
	}
	before := len(b.herdr.CallsSnapshot())
	c := codexLive{a.w}
	if err := c.SendResume(testCtx, foreign, "pane"); err == nil {
		t.Fatal("resume must refuse another wiring's client")
	}
	if err := c.InterruptForApply(testCtx, foreign, "pane"); err == nil {
		t.Fatal("interrupt must refuse another wiring's client")
	}
	if _, err := c.ApplyFastDuringTurn(testCtx, foreign, "pane", live.Settings{}, nil); err == nil {
		t.Fatal("apply-fast must refuse another wiring's client")
	}
	if _, err := c.Apply(testCtx, foreign, "pane", live.Settings{}, nil, nil, "", ""); err == nil {
		t.Fatal("apply must refuse another wiring's client")
	}
	if (codexScreens{a.w}).ClosePicker(testCtx, foreign, "pane") {
		t.Fatal("another wiring's client cannot close a picker")
	}
	if _, err := (promptRuns{a.w}).ExecutionTarget(testCtx, foreign, db.Run{}, db.Bot{}); err == nil {
		t.Fatal("every send path must refuse another wiring's client")
	}
	if got := b.herdr.CallsSnapshot()[before:]; len(got) != 0 {
		t.Fatalf("the other wiring's herdr must see nothing: %+v", got)
	}
	if got := a.herdr.CallsSnapshot(); len(got) != 0 {
		t.Fatalf("this wiring's herdr must see nothing: %+v", got)
	}
}

type countingTasks struct {
	ports.BgTasks
	n atomic.Int32
}

func (c *countingTasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	c.n.Add(1)
	c.BgTasks.Go(ctx, name, fn)
}

func TestBootVersionReadStartsNoTaskForANonCodexRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	tasks := &countingTasks{BgTasks: e.w.env.RT.BgTasks}
	e.w.env.RT.BgTasks = tasks
	e.w.SpawnBootVersionRead(testCtx, nil, "claude", "b", "r", "pane")
	if n := tasks.n.Load(); n != 0 {
		t.Fatalf("a non-codex run must not start a background read: %d", n)
	}
	e.w.SpawnBootVersionRead(testCtx, nil, "codex", "b", "r", "pane")
	tasks.BgTasks.(interface{ Wait() }).Wait()
	if n := tasks.n.Load(); n != 1 {
		t.Fatalf("a codex run starts exactly one: %d", n)
	}
}
