package hostgh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/ghauth"
)

type loginHosts struct{}

func (loginHosts) CurrentFence(_ context.Context, host string) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host}, nil
}
func (loginHosts) Resolve(string) (hostexec.HostEntry, bool) { return hostexec.HostEntry{}, false }

type loginExec struct {
	ports.HostExecPort
	mu       sync.Mutex
	switches int
	entered  chan struct{}
	release  chan struct{}
}

func (*loginExec) PortMode() ports.Mode { return ports.ModeReplay }
func (e *loginExec) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	if strings.Contains(script, "gh auth logout") {
		close(e.entered)
		select {
		case <-e.release:
			return ports.ExecResult{}, nil
		case <-ctx.Done():
			return ports.ExecResult{}, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return ports.ExecResult{}, err
	}
	if strings.Contains(script, "gh auth switch") {
		e.mu.Lock()
		e.switches++
		n := e.switches
		e.mu.Unlock()
		if n == 1 {
			return ports.ExecResult{ExitCode: 1, Stderr: "fake switch failure"}, nil
		}
		return ports.ExecResult{}, nil
	}
	e.mu.Lock()
	n := e.switches
	e.mu.Unlock()
	status := `{"hosts":{"github.com":[{"login":"fake-old","active":true,"state":"failure"},{"login":"fake-new","active":false,"state":"success"}]}}`
	if n >= 2 {
		status = `{"hosts":{"github.com":[{"login":"fake-new","active":true,"state":"success"}]}}`
	}
	return ports.ExecResult{Stdout: "AM_PATH /fake/gh\nAM_JSON_BEGIN\n" + status + "\nAM_JSON_END\n"}, nil
}
func (e *loginExec) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.switches }

func TestLoginAfterLogoutSurvivesDisconnectButStopsOnShutdown(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "disconnect", true: "shutdown"}[shutdown], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				exec := &loginExec{entered: make(chan struct{}), release: make(chan struct{})}
				svc, err := ghauth.New(ghauth.Deps{Hosts: loginHosts{}, Exec: exec, HTTP: &portstest.FakeAPIHTTP{}, Clock: portstest.NewFakeClock(0), Tasks: &portstest.FakeBgTasks{}})
				if err != nil {
					t.Fatal(err)
				}
				life, stop := context.WithCancel(context.Background())
				defer stop()
				Configure(Runtime{GitHub: svc, Shutdown: life})
				defer Reset()
				requestCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req := httptest.NewRequest(http.MethodPost, "/api/hosts/local/gh/login", strings.NewReader(`{"mode":"auto"}`)).WithContext(requestCtx)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-AM-Token", "fake-ui-token")
				req.SetPathValue("name", hosts.LocalHost)
				handler := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("fake-ui-token")})(serve(login))
				done := make(chan struct{})
				rec := httptest.NewRecorder()
				go func() { defer close(done); handler.ServeHTTP(rec, req) }()
				<-exec.entered
				if shutdown {
					stop()
					synctest.Wait()
					select {
					case <-done:
					default:
						close(exec.release)
						<-done
						t.Fatal("shutdown did not stop login")
					}
				} else {
					cancel()
					close(exec.release)
				}
				if !shutdown {
					<-done
				}
				if shutdown && exec.count() != 1 {
					t.Fatalf("switches=%d", exec.count())
				}
				if !shutdown && (exec.count() != 2 || rec.Code != http.StatusOK) {
					t.Fatalf("switches=%d status=%d body=%s", exec.count(), rec.Code, rec.Body.String())
				}
			})
		})
	}
}

func TestLoginOnRemovedHostReturnsNotFound(t *testing.T) {
	svc, err := ghauth.New(ghauth.Deps{
		Hosts: loginHosts{}, Exec: &loginExec{}, HTTP: &portstest.FakeAPIHTTP{},
		Clock: portstest.NewFakeClock(0), Tasks: &portstest.FakeBgTasks{},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.ForgetHost("removed")
	Configure(Runtime{GitHub: svc})
	defer Reset()
	req := httptest.NewRequest(http.MethodPost, "/api/hosts/removed/gh/login", strings.NewReader(`{"mode":"device"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Token", "fake-ui-token")
	req.SetPathValue("name", "removed")
	handler := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("fake-ui-token")})(serve(login))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"what":"host"`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
