package identitysync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func lcReason(t *testing.T, err error) string {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want an LcError, got %v", err)
	}
	return fmt.Sprint(lc.Body)
}

const syncRC = "alias cc4='CLAUDE_CONFIG_DIR=$HOME/cc4 claude'\n"

const remoteHasCC4 = "AM_ALIAS alias cc4='CLAUDE_CONFIG_DIR=$HOME/cc4 claude'\n"

func TestAnAliasAlreadyOnTheRemoteIsNeverWritten(t *testing.T) {
	rig := newSyncRig(t, syncRC, &fakeSyncExec{probe: syncProbe(remoteHasCC4)}, nil)
	doc, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
	if err != nil {
		t.Fatal(err)
	}
	row := doc["results"].([]any)[0].(map[string]any)
	if row["status"] != "skipped" || row["reason"] != "already_exists" {
		t.Fatalf("row = %v, want skipped already_exists", row)
	}
	if rig.exec.helperCalls() != 0 {
		t.Fatalf("the helper ran %d times for an alias the remote already has", rig.exec.helperCalls())
	}
}

func TestADryRunWritesNothingOnTheRemote(t *testing.T) {
	rig := newSyncRig(t, syncRC, &fakeSyncExec{}, nil)
	doc, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, true)
	if err != nil {
		t.Fatal(err)
	}
	row := doc["results"].([]any)[0].(map[string]any)
	if row["status"] != "would_create" || doc["dry_run"] != true {
		t.Fatalf("dry run reply = %v", doc)
	}
	if rig.exec.helperCalls() != 0 {
		t.Fatalf("dry run ran the helper %d times", rig.exec.helperCalls())
	}
}

func TestTheLocalHostIsRefusedAsAPlanTargetAndAnApplyTarget(t *testing.T) {
	exec := &fakeSyncExec{}
	rig := newSyncRig(t, syncRC, exec, nil)
	if _, err := rig.svc.Plan(context.Background(), "local"); err == nil || !strings.Contains(lcReason(t, err), "cannot_sync_local") {
		t.Fatalf("plan to local: %v", err)
	}
	if _, err := rig.svc.Apply(context.Background(), "local", []string{"cc4"}, false); err == nil || !strings.Contains(lcReason(t, err), "cannot_sync_local") {
		t.Fatalf("apply to local: %v", err)
	}
	if n := len(exec.cmds); n != 0 {
		t.Fatalf("a refused local target still ran %d remote commands", n)
	}
}

func TestAHelperErrorFailsTheSyncAndNeverReportsSuccess(t *testing.T) {
	t.Run("helper reply names an error", func(t *testing.T) {
		rig := newSyncRig(t, syncRC, &fakeSyncExec{helper: `{"error": "syntax_check_failed"}`}, nil)
		doc, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
		if err == nil || doc != nil {
			t.Fatalf("doc=%v err=%v, want a failed sync", doc, err)
		}
		if !strings.Contains(lcReason(t, err), "syntax_check_failed") {
			t.Fatalf("the failure must name the reason: %v", err)
		}
	})
	t.Run("the script exits nonzero", func(t *testing.T) {
		rig := newSyncRig(t, syncRC, &fakeSyncExec{helperRC: 1, helper: "Traceback"}, nil)
		doc, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false)
		if err == nil || doc != nil {
			t.Fatalf("doc=%v err=%v, want a failed sync", doc, err)
		}
	})
}

func TestTheWriteFinishesWhenTheRequestIsCanceledMidSync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec := &fakeSyncExec{onProbe: cancel}
	rig := newSyncRig(t, syncRC, exec, nil)
	doc, err := rig.svc.Apply(ctx, "m4p", []string{"cc4"}, false)
	if err != nil {
		t.Fatalf("the sync must finish after the request went away: %v", err)
	}
	row := doc["results"].([]any)[0].(map[string]any)
	if row["status"] != "created" || exec.helperCalls() != 1 {
		t.Fatalf("row=%v helper calls=%d", row, exec.helperCalls())
	}
}

func TestAStaleHostGenerationWritesNothing(t *testing.T) {
	exec := &fakeSyncExec{}
	rig := newSyncRig(t, syncRC, exec, &fakeSyncHosts{fenceGen: 1, resolveGen: 2})
	if _, err := rig.svc.Apply(context.Background(), "m4p", []string{"cc4"}, false); err == nil {
		t.Fatal("a host that changed generation must not be written")
	}
	if exec.helperCalls() != 0 {
		t.Fatalf("the helper ran %d times on a superseded host", exec.helperCalls())
	}
}
