package agy

import (
	"os"
	"testing"
)

func TestL32RemoteDispatcherMatchesGoldenWithAndWithoutAnInstance(t *testing.T) {
	for _, tc := range []struct{ name, instance string }{{"none", ""}, {"demo", "demo"}} {
		want, err := os.ReadFile("testdata/agy_remote_dispatch_" + tc.name + ".sh")
		if err != nil {
			t.Fatal(err)
		}
		got := RemoteDispatchScript("root", tc.instance)
		if got != string(want) {
			i := 0
			for i < len(got) && i < len(want) && got[i] == want[i] {
				i++
			}
			t.Errorf("instance %q: first difference at byte %d, Go %q golden %q", tc.instance, i, got[i:min(i+45, len(got))], want[i:min(i+45, len(want))])
		}
	}
}
