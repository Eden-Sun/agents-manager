package quota

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestMuseRefreshSkipsOnlyTheHostWhereMuseIsDisabled(t *testing.T) {
	t.Parallel()
	type ask struct{ host, kind string }
	var asked []ask
	fenced := 0
	d := MuseDeps{
		Disabled: func(_ context.Context, host, kind string) bool {
			asked = append(asked, ask{host, kind})
			return host == "m4p"
		},
		Fence: func(context.Context, string) (*ports.HostFence, error) {
			fenced++
			return nil, nil
		},
	}
	ok, err := d.RefreshMuse(context.Background(), "m4p")
	if ok || err != nil || fenced != 0 {
		t.Fatalf("a disabled host must run nothing: ok=%v err=%v fence calls=%d", ok, err, fenced)
	}
	ok, err = d.RefreshMuse(context.Background(), "box")
	if ok || err == nil || !strings.Contains(err.Error(), "unknown host `box`") || fenced != 1 {
		t.Fatalf("another host must go past the gate: ok=%v err=%v fence calls=%d", ok, err, fenced)
	}
	want := []ask{{"m4p", muse.Kind}, {"box", muse.Kind}}
	if len(asked) != len(want) || asked[0] != want[0] || asked[1] != want[1] {
		t.Fatalf("the gate must be asked per host for the muse kind: got %v", asked)
	}
}
