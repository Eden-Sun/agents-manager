//go:build unix

package promote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testStage(src, dest string) *Staged {
	return &Staged{Source: src, Dest: dest, Payload: map[string]any{"source": src, "dest": dest}, Save: func(string, map[string]any) error { return nil }}
}

func allowCopy(string) error { return nil }

func stagedRig(t *testing.T) *Staged {
	t.Helper()
	r := newRig(t, true)
	st := testStage(r.src(), r.dest())
	if err := st.stage(testSID); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestPreserveLateWritesAndReplay(t *testing.T) {
	r := newRig(t, true)
	before := mustRead(t, r.src())
	side := strings.TrimSuffix(r.dest(), ".jsonl")
	srcSide := strings.TrimSuffix(r.src(), ".jsonl")
	mustWrite(t, filepath.Join(srcSide, "x"), "original")
	st := testStage(r.src(), r.dest())
	if err := st.stage(testSID); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join("nested", "late.jsonl")
	hard := filepath.Join(side, "hard")
	external := filepath.Join(r.root, "external")
	mustWrite(t, external, "outside")
	if err := os.Chmod(external, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(external, hard); err != nil {
		t.Fatal(err)
	}
	st.Save = func(step string, p map[string]any) error {
		if step != "preserve" {
			t.Fatal(step)
		}
		appendTo(t, r.dest(), "late")
		mustWrite(t, filepath.Join(side, nested), "new")
		return nil
	}
	paths, err := st.Preserve(allowCopy)
	if err != nil || len(paths) != 2 {
		t.Fatal(paths, err)
	}
	if mustRead(t, paths[1]) != before+"late" || mustRead(t, filepath.Join(paths[0], nested)) != "new" || mustRead(t, r.src()) != before || mustRead(t, filepath.Join(srcSide, "x")) != "original" {
		t.Fatal("lost data")
	}
	if info, e := os.Stat(external); e != nil || info.Mode().Perm() != 0644 {
		t.Fatal(info, e)
	}
	for _, path := range paths {
		if !strings.Contains(path, ".preserved-") || strings.HasSuffix(path, ".jsonl") {
			t.Fatal(path)
		}
	}
	mustWrite(t, r.dest(), "replacement")
	again, err := LoadStaged(st.Payload, func(string, map[string]any) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	replay, e := again.Preserve(allowCopy)
	if e != nil || len(replay) != 2 || replay[1] != paths[1] || mustRead(t, r.dest()) != "replacement" {
		t.Fatal(replay, e)
	}
}

func TestPreserveCollisionAndGate(t *testing.T) {
	st := stagedRig(t)
	existing := filepath.Join(filepath.Dir(st.Dest), st.Saved[st.Dest])
	mustWrite(t, existing, "other")
	if _, err := st.Preserve(func(string) error { return errors.New("gate") }); err == nil || !exists(st.Dest) {
		t.Fatal("ignored write gate")
	}
	paths, err := st.Preserve(allowCopy)
	if err != nil || len(paths) != 1 || paths[0] == existing || mustRead(t, existing) != "other" || mustRead(t, paths[0]) != mustRead(t, st.Source) || exists(st.Dest) {
		t.Fatal(paths, err)
	}
}

func TestPreserveRefusesUnownedEntries(t *testing.T) {
	for _, kind := range []string{"legacy", "hardlink", "replaced", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			st := stagedRig(t)
			before := mustRead(t, st.Source)
			switch kind {
			case "legacy":
				st.DestIdentity = nil
			case "hardlink":
				if err := os.Link(st.Dest, st.Dest+".link"); err != nil {
					t.Fatal(err)
				}
			case "replaced", "symlink":
				if err := os.Rename(st.Dest, st.Dest+".moved"); err != nil {
					t.Fatal(err)
				}
				if kind == "symlink" {
					if err := os.Symlink(st.Source, st.Dest); err != nil {
						t.Fatal(err)
					}
				} else {
					mustWrite(t, st.Dest, "other")
				}
			}
			if _, err := st.Preserve(allowCopy); err == nil || !exists(st.Dest) || mustRead(t, st.Source) != before {
				t.Fatal("unowned entry changed")
			}
		})
	}
}

func TestStageJournalBeforePublication(t *testing.T) {
	r := newRig(t, true)
	r.f.save = func(step string, p map[string]any) error {
		if step == "staging" {
			if exists(r.dest()) || p["staged_identity"] == nil {
				t.Fatal("published before durable identity")
			}
			return errors.New("disk full")
		}
		return nil
	}
	if _, err := r.promote(Request{}); err == nil || len(r.f.steps) == 0 || exists(r.dest()) || r.f.childStopped {
		t.Fatal(err, r.f.steps)
	}
}

func TestSidePublishNeverReplacesAnotherDirectory(t *testing.T) {
	r := newRig(t, true)
	mustWrite(t, filepath.Join(strings.TrimSuffix(r.src(), ".jsonl"), "file"), "src")
	side := strings.TrimSuffix(r.dest(), ".jsonl")
	st := testStage(r.src(), r.dest())
	st.Save = func(step string, p map[string]any) error {
		if step == "staging" && st.SideIdentity != nil {
			if err := os.Mkdir(side, 0700); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
	if err := st.stage(testSID); err == nil {
		t.Fatal("overwrote existing directory")
	}
	paths, err := st.Preserve(allowCopy)
	if err != nil || len(paths) != 2 || !exists(side) || exists(filepath.Join(side, "file")) || mustRead(t, filepath.Join(paths[0], "file")) != "src" {
		t.Fatal(paths, err)
	}
}

func TestFinalIdentitySurvivesInterruptedCommit(t *testing.T) {
	st := stagedRig(t)
	appendTo(t, st.Source, "{}\n")
	var restart *Staged
	st.Save = func(step string, p map[string]any) error {
		if st.Next != nil {
			var err error
			restart, err = LoadStaged(p, func(string, map[string]any) error { return nil })
			return err
		}
		return errors.New("lost commit")
	}
	if err := st.Finalize(testSID); err == nil || restart == nil {
		t.Fatal(err)
	}
	if err := restart.Finalize(testSID); err != nil {
		t.Fatal(err)
	}
	paths, err := restart.Preserve(allowCopy)
	if err != nil || len(paths) != 1 || mustRead(t, paths[0]) != mustRead(t, st.Source) {
		t.Fatal(paths, err)
	}
}

func TestFailedPreserveIsRetriedAndNotAbandoned(t *testing.T) {
	r := newRig(t, true)
	r.f.checkpointErr = errors.New("stop")
	r.f.hits["promote_after_intent"] = func() {
		if err := os.Link(r.dest(), r.dest()+".link"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.promote(Request{}); err == nil || len(r.f.retries) != 1 || len(r.f.abandoned) != 0 || !exists(r.dest()) {
		t.Fatal(err, r.f.steps)
	}
}

func TestFinalSyncRefusesLateDestinationAppend(t *testing.T) {
	st := stagedRig(t)
	original := mustRead(t, st.Dest)
	appendTo(t, st.Source, "{}\n")
	st.Save = func(step string, p map[string]any) error {
		if st.Next != nil {
			appendTo(t, st.Dest, "late")
		}
		return nil
	}
	if err := st.Finalize(testSID); err == nil || mustRead(t, st.Dest) != original+"late" {
		t.Fatal("overwrote concurrent edit")
	}
}

func TestPublishDoesNotAdoptSubstitutedTemp(t *testing.T) {
	r := newRig(t, true)
	st := testStage(r.src(), r.dest())
	st.Save = func(step string, p map[string]any) error {
		if step == "staging" {
			tmp := filepath.Join(filepath.Dir(st.Dest), st.Saved[st.Dest])
			if err := os.Rename(tmp, tmp+".other"); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, tmp, "substitute")
		}
		return nil
	}
	if err := st.stage(testSID); err == nil || exists(r.dest()) {
		t.Fatal("substitution published")
	}
	if got := mustRead(t, filepath.Join(filepath.Dir(st.Dest), st.Saved[st.Dest])); got != "substitute" {
		t.Fatal(got)
	}
}

func TestPromoteRecordedPathRejectsPreservedTree(t *testing.T) {
	p := filepath.Join(t.TempDir(), "side.preserved-01", "child.jsonl")
	mustWrite(t, p, "{}")
	if _, err := PickRecorded("child", &p); err == nil {
		t.Fatal("recorded preserved file accepted")
	}
}
