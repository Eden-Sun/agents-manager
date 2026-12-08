package memproc

import (
	"fmt"
	"runtime"
	"testing"
)

func TestTheDefaultNativeProbeIsPickedPerPlatform(t *testing.T) {
	got := fmt.Sprintf("%T", NewLivePaneProbe(nil, nil, nil).Native)
	want := map[string]string{"linux": "*memproc.ProcFS", "windows": "memproc.WindowsProbe"}[runtime.GOOS]
	if want == "" {
		want = "<nil>"
	}
	if got != want {
		t.Fatalf("%s native = %s, want %s", runtime.GOOS, got, want)
	}
}
