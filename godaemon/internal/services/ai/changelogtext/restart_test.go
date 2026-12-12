package changelogtext

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func (b *bed) restart() {
	b.t.Helper()
	b.stop()
	synctest.Wait()
	b.start()
}

func TestATranslationCutByAShutdownIsInterruptedAtTheNextStart(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxPerHour = 1 })
		b.script(waitsFor(nil))
		started := in(0)
		fp := b.post(whole).Fingerprint
		synctest.Wait()
		b.stop()
		if a := b.onDisk(fp).last(); a.State != "in_flight" || !a.Sent || a.FinishedAt != nil {
			t.Fatalf("shutdown decided the outcome itself: %+v", a)
		}
		time.Sleep(10 * time.Minute)
		b.start()
		for range 2 {
			got := b.get(whole)
			a := got.Attempts[0]
			if got.failure() != "interrupted//restart" || !a.Sent || a.Usage != nil || len(got.Attempts) != 1 || a.StartedAt != started {
				t.Errorf("after the restart: %s", got.raw)
			}
			if a.FinishedAt == nil || *a.FinishedAt != in(0) {
				t.Errorf("finished at %v, want the time of the restart", a.FinishedAt)
			}
		}
		if got := b.onDisk(fp); got.Status != "interrupted" || got.last().State != "interrupted" {
			t.Errorf("on disk: %+v", got)
		}
		if got := b.post(whole); got.failure() != "failed/budget/hourly" {
			t.Errorf("the lost send still counts as spent: %s", got.raw)
		}
		b.wantSent(1, "with the budget used up")
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxPerHour = 0 })
		b.script(good)
		b.post(whole)
		if got := b.get(whole); got.Status != "completed" || len(got.Attempts) != 2 || got.Attempts[0].State != "interrupted" {
			t.Errorf("asked again by hand: %s", got.raw)
		}
		b.wantSent(2, "asked again by hand")
	})
}

func TestAReservationLeftByAShutdownWasNeverSent(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxPerHour = 1 })
		b.script(waitsFor(nil))
		fp := b.post(whole).Fingerprint
		synctest.Wait()
		b.stop()
		j := b.onDisk(fp)
		j.last().State, j.last().Sent = stateReserved, false
		if err := b.svc.store().save(t.Context(), b.svc.store().path(fp), *j); err != nil {
			t.Fatal(err)
		}
		b.start()
		if got := b.get(whole); got.failure() != "interrupted//not_sent" || got.Attempts[0].Sent || got.Attempts[0].Usage != nil {
			t.Errorf("after the restart: %s", got.raw)
		}
		b.wantSent(1, "looking does not send")
		b.script(good)
		b.post(whole)
		if got := b.get(whole); got.Status != "completed" || len(got.Attempts) != 2 || got.Attempts[0].Sent {
			t.Errorf("asked again: %s", got.raw)
		}
		b.wantSent(2, "the unsent one used no budget")
	})
}

func TestEveryFirstCallAfterAStartSettlesOldWork(t *testing.T) {
	for name, first := range map[string]func(b *bed){
		"another range":       func(b *bed) { b.get(upTo("2.1.5", "2.1.5")) },
		"turned off":          func(b *bed) { b.set(func(c *config.ChangelogTranslateCfg) { c.Enabled = false }); b.get(whole) },
		"unchecked language":  func(b *bed) { b.set(func(c *config.ChangelogTranslateCfg) { c.Lang = "xx" }); b.get(whole) },
		"a background update": func(b *bed) { b.kinds("codex"); b.script(good); b.svc.AutoKick(b.t.Context(), "codex", "", "2.1.5") },
	} {
		t.Run(name, func(t *testing.T) {
			onBed(t, func(t *testing.T, b *bed) {
				b.script(waitsFor(nil))
				fp := b.post(whole).Fingerprint
				synctest.Wait()
				b.restart()
				first(b)
				if got := b.onDisk(fp).state(); got != "interrupted" {
					t.Errorf("state = %s, want interrupted", got)
				}
			})
		})
	}
}

func TestWorkOfThisRunIsNotMistakenForOldWork(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		release := make(chan struct{})
		b.script(waitsFor(release))
		b.post(whole)
		time.Sleep(5 * time.Minute)
		for range 3 {
			if got := b.get(whole); got.Status != "in_flight" {
				t.Fatalf("while it runs: %s", got.raw)
			}
		}
		close(release)
		if got := b.get(whole); got.Status != "completed" || len(got.Attempts) != 1 {
			t.Errorf("once it finished: %s", got.raw)
		}
		b.restart()
		if got := b.post(whole); got.Status != "completed" {
			t.Errorf("a finished one after a restart: %s", got.raw)
		}
		b.wantSent(1, "in both runs")
	})
}
