package trust

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

type changingStore struct {
	localfs.FS
	writes int
	always bool
}

func (f *changingStore) WriteFileAtomicChecked(ctx context.Context, path string, data []byte, mode os.FileMode, check func() error) error {
	return f.FS.WriteFileAtomicChecked(ctx, path, data, mode, func() error {
		f.writes++
		if f.always || f.writes == 1 {
			if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"oauthAccount":{},"external":%d}`, f.writes)), mode); err != nil {
				return err
			}
		}
		return check()
	})
}

func TestTrustRechecksStagedWrite(t *testing.T) {
	for _, always := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "config.json")
		l28Write(t, path, `{"oauthAccount":{}}`)
		f := &changingStore{always: always}
		changed, err := UpdateFile(t.Context(), f, path, OnboardedMerge)
		got := l28JSON(t, l28Read(t, path))
		st, statErr := os.Stat(path)
		if statErr != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("mode: %v %v", st, statErr)
		}
		if always {
			if changed || err == nil || f.writes != localRaceAttempts || len(got) != 2 || got["external"] != float64(localRaceAttempts) {
				t.Fatalf("exhausted: %v %v %v", got, changed, err)
			}
		} else if !changed || err != nil || got["external"] != float64(1) || got["hasCompletedOnboarding"] != true {
			t.Fatalf("merged: %v %v %v", got, changed, err)
		}
	}
}

func TestRemoteTrustRechecksStagedWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	script := remoteWriteScript("'"+path+"'", "missing", "merged")
	script = strings.Replace(script, "if [ -f \"$F\" ]; then chmod", "printf external > \"$F\"\nif [ -f \"$F\" ]; then chmod", 1)
	out, err := exec.Command("sh", "-c", script).CombinedOutput()
	if err != nil || string(out) != "AM_TRUST_CHANGED\n" || l28Read(t, path) != "external" {
		t.Fatalf("%s %v", out, err)
	}
}
