package configcheck

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestLeaseTTLBoundsAreInclusive(t *testing.T) {
	for ttl, ok := range map[uint64]bool{9: false, 10: true, 86400: true, 86401: false} {
		c := config.DefaultConfig()
		c.Build.LeaseTTLSecs = ptr(ttl)
		if err := Validate(c); (err == nil) != ok {
			t.Errorf("lease_ttl_secs=%d: %v", ttl, err)
		}
	}
	c := config.DefaultConfig()
	c.Build.LeaseTTLSecs = ptr(uint64(9))
	mustFail(t, "below", c, "[build] lease_ttl_secs must be 10..=86400, got 9")
}

func TestEnvEntryCountAndValueLengthBounds(t *testing.T) {
	env := func(n, size int) map[string]string {
		m := map[string]string{}
		for i := 0; i < n; i++ {
			m["K"+strings.Repeat("A", i)] = strings.Repeat("v", size)
		}
		return m
	}
	for _, c := range []struct {
		n, size int
		want    string
	}{{128, 1, ""}, {129, 1, "env has too many entries (max 128)"}, {1, 8192, ""}, {1, 8193, "env `K` value is too long (max 8192 bytes)"}} {
		b := bot(ptr("b1"), "worker")
		b.Env = env(c.n, c.size)
		cfg := withProjects(proj(ptr("p1"), "demo", b))
		if c.want == "" {
			if err := Validate(cfg); err != nil {
				t.Errorf("n=%d size=%d: %v", c.n, c.size, err)
			}
			continue
		}
		mustFail(t, c.want, cfg, c.want)
	}
}

func TestASpecialistWithAWhitespaceTrackIsRefused(t *testing.T) {
	for track, ok := range map[string]bool{"": false, "  \t": false, " ui ": true} {
		b := bot(ptr("b1"), "worker")
		b.Role, b.Track = ptr("specialist"), ptr(track)
		cfg := withProjects(proj(ptr("p1"), "demo", b))
		if err := Validate(cfg); (err == nil) != ok {
			t.Errorf("track=%q: %v", track, err)
		}
	}
	b := bot(ptr("b1"), "worker")
	b.Role = ptr("specialist")
	mustFail(t, "missing", withProjects(proj(ptr("p1"), "demo", b)), "track_required")
}

func TestTheAuditDiffCountsTheSameBotOnce(t *testing.T) {
	twice := parse(t, "[[projects]]\nid='p1'\npath='/a'\nlabel='one'\n[[projects.bots]]\nid='b1'\nname='w'\nkind='claude'\n[[projects]]\nid='p1'\npath='/a'\nlabel='one'\n[[projects.bots]]\nid='b1'\nname='w'\nkind='claude'\n")
	d := ConfigDiff(twice, config.DefaultConfig())
	if d.BotsBefore != 1 || d.ProjectsBefore != 1 || strings.Join(d.RemovedBots, ",") != "b1(w)" || strings.Join(d.RemovedProjects, ",") != "p1(one)" {
		t.Fatalf("%+v", d)
	}
	renamed := parse(t, "[[projects]]\nid='p1'\npath='/a'\nlabel='one'\n[[projects.bots]]\nid='b1'\nname='x'\nkind='claude'\n")
	if d := ConfigDiff(twice, renamed); d.BotsBefore != 1 || d.BotsAfter != 1 || len(d.RemovedBots)+len(d.AddedBots) != 0 {
		t.Fatalf("a rename keeps the id and is neither removed nor added: %+v", d)
	}
}
