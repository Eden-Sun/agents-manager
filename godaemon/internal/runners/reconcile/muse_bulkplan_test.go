package reconcile

import (
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func museCand(name, state, status string, hasUpdate bool, jobs *uint32, unreadable bool) Cand {
	c := cand(name, muse.Kind, state, status, hasUpdate, false)
	c.BackgroundJobs = jobs
	c.JobsUnreadable = unreadable
	return c
}

func TestAMuseWithAnUpdateNoticeJoinsTheBatchLikeClaudeAndCodex(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{
		cand("cl", "claude", "running", "idle", true, false),
		museCand("mu", "running", "idle", true, u32(0), false),
		cand("co", "codex", "running", "idle", true, false),
	})
	if !reflect.DeepEqual(names(goList), []string{"cl", "mu", "co"}) || len(skip) != 0 {
		t.Fatalf("%v %+v", names(goList), skip)
	}
}

func TestAMuseThatIsBusyOrHasBackgroundWorkIsSkippedWithItsReason(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{
		museCand("busy", "running", "working", true, u32(0), false),
		museCand("bg", "running", "idle", true, u32(2), false),
	})
	if len(goList) != 0 {
		t.Fatal(names(goList))
	}
	if !reflect.DeepEqual(skipCodes(skip), []string{"working", "background_jobs"}) {
		t.Fatalf("%+v", skip)
	}
}

func TestAMuseWhoseBackgroundWorkCannotBeReadIsSkippedNotRestarted(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{museCand("unk", "running", "idle", true, u32(0), true)})
	if len(goList) != 0 || !reflect.DeepEqual(skipCodes(skip), []string{"state_unreadable"}) {
		t.Fatalf("%v %+v", names(goList), skip)
	}
}

func TestAMuseWithoutAnUpdateNoticeIsNotACandidateAtAll(t *testing.T) {
	t.Parallel()
	goList, skip := Plan([]Cand{museCand("same", "running", "idle", false, u32(0), false)})
	if len(goList) != 0 || len(skip) != 0 {
		t.Fatalf("%v %+v", names(goList), skip)
	}
}
