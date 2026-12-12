//go:build unix

package transcriptstage

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

func ts3Setup(t *testing.T, srcContent, destContent string) (string, string) {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte(srcContent), 0o644); err != nil {
		t.Fatal(err)
	}
	destDir := filepath.Join(root, "new", "projects", "key")
	if destContent != "" {
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(destDir, "sid.jsonl"), []byte(destContent), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return src, destDir
}

const ts3ChildEnv = "TS3_FSIZE_CHILD"

func TestTS3StageFileCopyFailureLeavesDestinationAndNoTemp(t *testing.T) {
	if os.Getenv(ts3ChildEnv) == "1" {
		ts3FileLimitChild(t, os.Getenv("TS3_SRC"), os.Getenv("TS3_DEST"))
		return
	}
	srcContent := "private conversation" + strings.Repeat(" and later turns", 4000)
	src, destDir := ts3Setup(t, srcContent, "private conversation")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), ts3ChildEnv+"=1", "TS3_SRC="+src, "TS3_DEST="+destDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("file-size-limited child failed: %v\n%s", err, out)
	}
}

func ts3FileLimitChild(t *testing.T, src, destDir string) {
	t.Helper()
	var orig unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &orig); err != nil {
		t.Fatal(err)
	}
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGXFSZ)
	defer signal.Stop(sigCh)
	limited := unix.Rlimit{Cur: 4096, Max: orig.Max}
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &limited); err != nil {
		t.Fatal(err)
	}
	if _, err := StageFile(src, destDir, "sid.jsonl"); err == nil {
		t.Fatal("StageFile succeeded past the file-size limit, want mid-copy failure")
	}
	got, err := os.ReadFile(filepath.Join(destDir, "sid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "private conversation" {
		t.Fatalf("dest after failed copy = %q, want untouched", got)
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"sid.jsonl"}) {
		t.Fatalf("dest dir after failed copy = %v, want only sid.jsonl (no .stage-* temp)", names)
	}
}

func TestTS3ConcurrentFirstStagersBothSucceed(t *testing.T) {
	for round := 0; round < 10; round++ {
		src, destDir := ts3Setup(t, "private conversation", "")
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]error, 2)
		outcomes := make([]Outcome, 2)
		for i := range 2 {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				staged, err := StageFile(src, destDir, "sid.jsonl")
				outcomes[i] = staged.Outcome
				results[i] = err
			}(i)
		}
		close(start)
		wg.Wait()
		for i, err := range results {
			if err != nil {
				t.Fatalf("round %d stager %d error = %v (outcomes %v)", round, i, err, outcomes)
			}
		}
		got, err := os.ReadFile(filepath.Join(destDir, "sid.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "private conversation" {
			t.Fatalf("round %d dest = %q", round, got)
		}
		entries, err := os.ReadDir(destDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "sid.jsonl" {
			t.Fatalf("round %d dest dir has %d entries, want only sid.jsonl", round, len(entries))
		}
	}
}

func ts3DeleteTempDuringStage(t *testing.T, src, destDir, wantDest string) {
	t.Helper()
	var saw atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			entries, err := os.ReadDir(destDir)
			if err == nil {
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), ".sid.jsonl.stage-") {
						_ = os.Remove(filepath.Join(destDir, e.Name()))
						saw.Store(true)
						return
					}
				}
			}
			runtime.Gosched()
		}
	}()
	_, stageErr := StageFile(src, destDir, "sid.jsonl")
	<-done
	if !saw.Load() {
		t.Fatal("deleter never saw the staging temp; the restore path was not exercised")
	}
	if stageErr == nil {
		t.Fatal("StageFile succeeded after its temp was deleted, want the rename failure")
	}
	got, err := os.ReadFile(filepath.Join(destDir, "sid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != wantDest {
		t.Fatalf("dest after restore = %q… want the original destination restored", got[:min(len(got), 32)])
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sid.jsonl" {
		t.Fatalf("dest dir after restore has %d entries, want only sid.jsonl", len(entries))
	}
}

func TestTS3StageFileRestoresPrefixDestinationWhenTempVanishes(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 262144)
	src, destDir := ts3Setup(t, big, big[:64])
	ts3DeleteTempDuringStage(t, src, destDir, big[:64])
}

func TestTS3StageFileRestoresDivergedDestinationWhenTempVanishes(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 262144)
	dest := strings.Repeat("Z", 1024)
	src, destDir := ts3Setup(t, big, dest)
	ts3DeleteTempDuringStage(t, src, destDir, dest)
}

func ts3RaceCollision(t *testing.T, src, destDir, destPrefix string) bool {
	t.Helper()
	config, parts, err := projectsParts(destDir)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := fsbound.OpenBoundDir(config, parts, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	stop := make(chan struct{})
	var won atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			name := fmt.Sprintf(".winner-%d", i)
			if err := os.WriteFile(filepath.Join(destDir, name), []byte(destPrefix), 0o600); err != nil {
				continue
			}
			if err := fsbound.RenameNoreplaceIn(dir, name, "sid.jsonl"); err == nil {
				won.Store(true)
				return
			}
			_ = os.Remove(filepath.Join(destDir, name))
		}
	}()
	staged, stageErr := StageFile(src, destDir, "sid.jsonl")
	close(stop)
	wg.Wait()
	if !won.Load() {
		return false
	}
	if stageErr != nil {
		t.Fatalf("StageFile after losing the rename race = %v (outcome %v)", stageErr, staged.Outcome)
	}
	got, err := os.ReadFile(filepath.Join(destDir, "sid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), destPrefix) || len(got) <= len(destPrefix) {
		t.Fatalf("dest after collision = %d bytes, want the full source staged", len(got))
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sid.jsonl" {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("dest dir after collision = %v, want only sid.jsonl (backup cleaned)", names)
	}
	return true
}

func TestTS3StageFileCollisionCleansUpBackup(t *testing.T) {
	destPrefix := "private conversation"
	srcContent := destPrefix + strings.Repeat(" and later turns", 60000)
	for attempt := 0; attempt < 100; attempt++ {
		src, destDir := ts3Setup(t, srcContent, destPrefix)
		if ts3RaceCollision(t, src, destDir, destPrefix) {
			return
		}
	}
	t.Fatal("the rename collision never happened within the attempt budget")
}

func TestPreservedSideCannotResumeEvenInSameIdentity(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	dir := filepath.Join(projects, "side.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "sid.jsonl")
	if err := os.WriteFile(p, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if HasClaudeShape(p) || IsClaudeTranscript(p) || (Stager{}).SwitchIdentity("bot", p, projects) != Missing {
		t.Fatal("resumed preserved copy")
	}
}
