package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
)

func relayStartEnv(t *testing.T) (*env, relayStartBarrier) {
	t.Helper()
	e := expertPromptEnv(t)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, role) VALUES ('wk','p','start-worker','claude','hw','t','user','executor')")
	scope := expertcluster.ScopeAll()
	e.f.scope = &scope
	bg := relayStartBarrier{Background: appstate.NewBackground(), entered: make(chan struct{}, 2)}
	runtime.Load().Tasks = bg
	t.Cleanup(func() { bg.Stop(); bg.Wait() })
	return e, bg
}

func relayStartRequest(e *env, ctx context.Context) *httptest.ResponseRecorder {
	return e.serve(e.req(http.MethodPost, "/api/bots/wk/prompt", `{"text":"work","client_request_id":"autostart","expect_result":true}`, asMgr).WithContext(ctx))
}

func TestRelayAutostartTimesOutAt25SecondsAndRetryWaitsForTheSameRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, bg := relayStartEnv(t)
		e.f.start = func(bot string) error {
			e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('worker',?,'starting','unknown','t')", bot)
			return nil
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- relayStartRequest(e, context.Background()) }()
		<-bg.entered
		synctest.Wait()
		start := time.Now()
		w := <-done
		want(t, w, http.StatusServiceUnavailable, `{"error":"member_start_timeout","message":"start-worker 自動啟動等待就緒逾時；啟動可能仍在進行","sent":false}`)
		if elapsed := time.Since(start); elapsed != 25*time.Second || len(bg.Unfinished()) != 1 {
			t.Fatalf("elapsed=%v unfinished=%v", elapsed, bg.Unfinished())
		}
		go func() { done <- relayStartRequest(e, context.Background()) }()
		<-bg.entered
		synctest.Wait()
		if len(bg.Unfinished()) != 2 {
			t.Fatalf("retry did not wait alongside the first start: %v", bg.Unfinished())
		}
		e.exec(t, "UPDATE runs SET state='running',agent_status='idle' WHERE id='worker'")
		w = <-done
		bg.Wait()
		v := decode(t, w.Body.String())
		if w.Code != http.StatusOK || v["turn_id"] != "t1" {
			t.Fatalf("retry: %d %s", w.Code, w.Body)
		}
		e.calls(t, "start:wk,queue-if-busy:wk:work:relay-request:"+v["request_id"].(string)+":[]:false:-")
	})
}

type relayStartBarrier struct {
	*appstate.Background
	entered chan struct{}
	release chan struct{}
}

func (b relayStartBarrier) Go(ctx context.Context, name string, fn func(context.Context)) {
	b.Background.Go(ctx, name, func(work context.Context) {
		b.entered <- struct{}{}
		if b.release != nil {
			<-b.release
		}
		fn(work)
	})
}

func TestRelayAutostartSurvivesCallerDisconnectButNotShutdownBeforeStart(t *testing.T) {
	for _, action := range []string{"disconnect", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, bg := relayStartEnv(t)
				bg.release = make(chan struct{})
				runtime.Load().Tasks = bg
				e.f.start = func(bot string) error {
					e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('worker',?,'running','idle','t')", bot)
					return nil
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- relayStartRequest(e, ctx) }()
				<-bg.entered
				synctest.Wait()
				if action == "shutdown" {
					bg.Stop()
				} else {
					cancel()
				}
				synctest.Wait()
				close(bg.release)
				w := <-done
				bg.Wait()
				run, err := runtime.Load().activeRun(context.Background(), "wk")
				if err != nil {
					t.Fatal(err)
				}
				if action == "shutdown" {
					e.calls(t, "")
					if run != nil || w.Code != http.StatusServiceUnavailable || decode(t, w.Body.String())["error"] != "member_start_failed" {
						t.Fatalf("run=%v response=%d %s", run, w.Code, w.Body)
					}
				} else {
					e.calls(t, "start:wk")
					if run == nil || run.State != "running" {
						t.Fatalf("run=%v", run)
					}
				}
			})
		})
	}
}

func TestRelayAutostartShutdownInterruptsTheReadinessPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, bg := relayStartEnv(t)
		e.exec(t, "INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('worker','wk','starting','unknown','t')")
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- relayStartRequest(e, context.Background()) }()
		<-bg.entered
		synctest.Wait()
		start := time.Now()
		bg.Stop()
		bg.Wait()
		w := <-done
		if time.Since(start) != 0 || w.Code != http.StatusServiceUnavailable || decode(t, w.Body.String())["error"] != "member_start_failed" {
			t.Fatalf("elapsed=%v response=%d %s", time.Since(start), w.Code, w.Body)
		}
		e.calls(t, "")
	})
}

func TestRelayAutostartPanicFailsOnlyTheRequest(t *testing.T) {
	e, bg := relayStartEnv(t)
	e.f.start = func(string) error { panic("starter fault") }
	w := relayStartRequest(e, context.Background())
	bg.Wait()
	v := decode(t, w.Body.String())
	if w.Code != http.StatusServiceUnavailable || v["error"] != "member_start_failed" || v["sent"] != false || !strings.Contains(v["message"].(string), "starter fault") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.calls(t, "start:wk")
}
