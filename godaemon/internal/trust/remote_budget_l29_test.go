package trust

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type l29HungExec struct{ release chan struct{} }

func (l29HungExec) PortMode() ports.Mode { return ports.ModeReplay }

func (e l29HungExec) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	<-e.release
	return ports.ExecResult{}, context.Canceled
}

func (l29HungExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return context.Canceled
}

func (l29HungExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, context.Canceled
}

func TestAHungRemoteGivesTheStartAWarningWithinTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := l29HungExec{make(chan struct{})}
		defer close(exec.release)
		auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
		auth.SetExec(exec)
		auth.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu"}})
		s, err := New(Deps{
			Files: localfs.New(), Exec: exec, Auth: auth, Now: time.Now, LocalHome: t.TempDir,
			IdentityEnv: func(context.Context, string, string) map[string]string { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		errs := s.ForStart(context.Background(), db.Bot{ID: "b", Kind: "claude", EnvJSON: "{}"}, "gpu", "/home/user/zz-proj")
		if took := time.Since(begin); took != 8*time.Second {
			t.Errorf("要在 8 秒的總預算到時回來：%v", took)
		}
		if len(errs) != 1 || !strings.Contains(errs[0], "gpu: pre-trusting the working directory took longer than 8s") {
			t.Errorf("逾時只回一則警告：%v", errs)
		}
	})
}
