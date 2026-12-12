package stop

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) beginPromote() string {
	e.t.Helper()
	store := &intents.Store{Core: e.s.d.Store}
	id, err := store.BeginPromote(bg, "b", "local", "boot", "", map[string]any{}, 3600)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func TestPromoteStopCommitsProtectionBeforeTouchingHerdr(t *testing.T) {
	t.Run("committed", func(t *testing.T) {
		e := newEnv(t)
		id := e.beginPromote()
		observed := false
		e.s.race = func(point, _ string) {
			if point == "stop_before_stopped" {
				observed = e.state() == "stopping" && e.str("SELECT json_extract(body,'$.intent_id') FROM supervisor_notes WHERE kind='promote_retirement_protection'") == id
			}
		}
		e.locked(func(g ports.BotLockGuard) {
			if done, err := e.s.StopForPromoteLocked(bg, g, "r", id); !done || err != nil {
				t.Fatalf("stop: %t %v", done, err)
			}
		})
		if !observed || e.h.count("agent.send_keys:ctrl+c") != 2 {
			t.Fatalf("unprotected stop: protected=%t calls=%v", observed, e.h.calls)
		}
	})
	t.Run("unwritable", func(t *testing.T) {
		e := newEnv(t)
		id := e.beginPromote()
		e.exec("CREATE TRIGGER reject_promote_note BEFORE INSERT ON supervisor_notes BEGIN SELECT RAISE(ABORT,'note failed'); END")
		e.locked(func(g ports.BotLockGuard) {
			if done, err := e.s.StopForPromoteLocked(bg, g, "r", id); done || err == nil {
				t.Fatalf("stop: %t %v", done, err)
			}
		})
		if e.state() != "running" || e.h.count("agent.send_keys:ctrl+c") != 0 {
			t.Fatalf("a failed note left a partial stop: %s %v", e.state(), e.h.calls)
		}
	})
}

func TestUnsentPromoteStopReleasesOnlyItsNewProtection(t *testing.T) {
	for _, inherited := range []bool{false, true} {
		name := "fresh"
		if inherited {
			name = "inherited"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id := e.beginPromote()
			store := &intents.Store{Core: e.s.d.Store}
			if inherited {
				if err := store.Core.Write(bg, func(q db.CoreConn) error {
					_, err := intents.ProtectPromoteStopOn(bg, q, "b", "prior-run", id)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Abandon(bg, id, "start failed; rolled back"); err != nil {
					t.Fatal(err)
				}
				id = e.beginPromote()
			}
			e.turn("t1", "in_flight")
			e.exec("CREATE TRIGGER reject_turn_failure BEFORE UPDATE ON turns BEGIN SELECT RAISE(ABORT,'turn failed'); END")
			e.locked(func(g ports.BotLockGuard) {
				if _, err := e.s.StopForPromoteLocked(bg, g, "r", id); err == nil {
					t.Fatal("expected the pre-dispatch error")
				}
			})
			if _, err := store.Abandon(bg, id, "stop failed; rolled back"); err != nil {
				t.Fatal(err)
			}
			if err := store.Core.Read(func(q db.CoreConn) error {
				protected, err := intents.PromoteProtectedOn(bg, q, "b")
				if err != nil || protected != inherited || e.h.count("agent.send_keys:ctrl+c") != 0 {
					t.Fatalf("protected=%t inherited=%t err=%v sends=%v", protected, inherited, err, e.h.calls)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
