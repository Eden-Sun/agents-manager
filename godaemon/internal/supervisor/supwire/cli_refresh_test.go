package supwire

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestTheCLIRefreshStepInstallsTheEmbeddedScriptAndNeverFailsStartup(t *testing.T) {
	e := newEnv(t)
	e.cfg.FS = localfs.New()
	w := e.build()
	s := e.cfg.Store

	patrol := filepath.Join(e.cfg.DataDir, "supervisor", "AGM")
	broken := t.TempDir()
	unset := responder.Dir(e.cfg.DataDir)
	for _, dir := range []string{filepath.Join(patrol, "bin"), filepath.Join(broken, "bin", "agm"), filepath.Join(unset, "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.bot("patrol-bot")
	if err := store.SetEnv(e.ctx, s, "patrol-bot", "p", "ignored"); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE supervisors SET cwd=NULL WHERE id=?", store.SupervisorID)

	step := w.Recover()[0]
	if step.Name != StepCLIRefresh || step.Order != OrderSupervisor {
		t.Fatalf("first recovery step = %d %q", step.Order, step.Name)
	}
	if err := step.Run(e.ctx); err != nil {
		t.Fatalf("cli refresh = %v", err)
	}
	bin := filepath.Join(patrol, "bin", "agm")
	got, err := os.ReadFile(bin)
	if err != nil || string(got) != fixtureCLI {
		t.Fatalf("a patrol row without a cwd must use the default directory: %q %v", got, err)
	}
	if st, err := os.Stat(bin); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("installed CLI mode = %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(unset, "bin", "agm")); !os.IsNotExist(err) {
		t.Fatalf("a role without a bot must not be refreshed: %v", err)
	}

	e.bot("responder-bot")
	if err := store.SetRoleEnv(e.ctx, s, store.RoleResponder, "responder-bot", "p", "ignored"); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE supervisor_roles SET cwd=NULL WHERE role='responder'")
	if err := step.Run(e.ctx); err != nil {
		t.Fatalf("cli refresh = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(unset, "bin", "agm")); err != nil || string(got) != fixtureCLI {
		t.Fatalf("a responder row without a cwd must use the default directory: %q %v", got, err)
	}

	if err := store.SetRoleEnv(e.ctx, s, store.RoleResponder, "responder-bot", "p", broken); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(e.ctx); err != nil {
		t.Fatalf("a role that cannot be refreshed must not fail startup: %v", err)
	}
	if n := e.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='agm_cli_stale' AND event_key LIKE 'agm_cli_stale:responder:%'"); n != 1 {
		t.Fatalf("stale CLI inbox rows = %d", n)
	}
}
