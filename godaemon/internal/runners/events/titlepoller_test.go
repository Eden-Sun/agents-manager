package events

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func titleEnv(main string, defaultUp bool, hosts ...TitleHost) (*TitlePoller, *[]string) {
	var polled []string
	p, _ := NewTitlePoller(TitleDeps{
		Hosts: func(context.Context) []TitleHost { return hosts },
		SessionFor: func(_ context.Context, host string) (string, bool) {
			if host == "nosession" {
				return "", false
			}
			return "s-" + host, true
		},
		Poll: func(_ context.Context, host, session, fallback string) {
			polled = append(polled, host+"/"+session+"/"+fallback)
		},
		MainSession:      func() string { return main },
		DefaultConnected: func() bool { return defaultUp },
	})
	return p, &polled
}

func TestTitleRoundPollsLocalAndConnectedHostsThenTheDefaultSession(t *testing.T) {
	t.Parallel()
	hosts := []TitleHost{
		{Name: LocalHost, Local: true},
		{Name: "far", Connected: true},
		{Name: "down"},
		{Name: "nosession", Connected: true},
	}
	p, polled := titleEnv("main", true, hosts...)
	p.Round(context.Background())
	want := []string{"local/s-local/s-local", "far/s-far/s-far", "local/default/main"}
	if !reflect.DeepEqual(*polled, want) {
		t.Fatalf("polled %v, want %v", *polled, want)
	}
}

func TestTitleRoundSkipsTheDefaultSessionWhenItIsTheMainOneOrDisconnected(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		main string
		up   bool
	}{{"default", true}, {"main", false}} {
		p, polled := titleEnv(c.main, c.up, TitleHost{Name: LocalHost, Local: true})
		p.Round(context.Background())
		if !reflect.DeepEqual(*polled, []string{"local/s-local/s-local"}) {
			t.Fatalf("main=%s up=%v polled %v", c.main, c.up, *polled)
		}
	}
}

func TestTitlePollerWaitsOnePeriodBeforeTheFirstRoundAndStopsWithItsContext(t *testing.T) {
	t.Parallel()
	p, polled := titleEnv("default", false, TitleHost{Name: LocalHost, Local: true})
	p.every = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the title poller must stop with its context")
	}
	if len(*polled) != 0 {
		t.Fatalf("no round may run before the first period elapses, got %v", *polled)
	}
}

func TestTitlePollerRefusesAMissingDependencyAndKeepsTheRustPeriod(t *testing.T) {
	t.Parallel()
	if _, err := NewTitlePoller(TitleDeps{}); err == nil {
		t.Fatal("a title poller without dependencies must be refused")
	}
	src, err := os.ReadFile("../../../../daemon/src/runners/events.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "const TITLE_POLL: std::time::Duration = std::time::Duration::from_secs(4);") || TitlePollEvery != 4*time.Second {
		t.Fatal("the title poll period must stay at the Rust value of 4 seconds")
	}
	if !strings.Contains(string(src), `spawn_periodic(&app, "title poller", TITLE_POLL, TITLE_POLL,`) {
		t.Fatal("Rust no longer waits one period before the first title round; revisit TitlePoller.Run")
	}
}
