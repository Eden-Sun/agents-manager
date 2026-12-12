package changelogtext

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func (b *bed) translateWhole() answer {
	b.t.Helper()
	b.script(good)
	b.post(whole)
	done := b.get(whole)
	if done.Status != "completed" {
		b.t.Fatalf("the wide translation did not finish: %s", done.raw)
	}
	return done
}

func TestAWiderTranslationAnswersNarrowerRangesWithoutASend(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxPerHour = 1 })
		wide := b.translateWhole()
		for _, c := range []struct{ from, to, version string }{{"2.1.4", "2.1.5", "2.1.5"}, {"2.1.3", "2.1.4", "2.1.4"}} {
			for name, ask := range map[string]func(Query) answer{"get": b.get, "post": b.post} {
				got := ask(upTo(c.from, c.to))
				if got.Status != "completed" || !got.Reused || got.Coverage != "full" || got.Error != "" {
					t.Errorf("%s %s: %s", name, c.version, got.raw)
				}
				if len(got.Sections) != 1 || got.Sections[0] != (outSection{Version: c.version, Body: "繁中 " + c.version}) {
					t.Errorf("%s %s: sections %v", name, c.version, got.Sections)
				}
				if got.Fingerprint == wide.Fingerprint || len(got.Summary) != 0 || len(got.Attempts) != 0 {
					t.Errorf("%s %s: the wide job's own details leaked into the answer: %s", name, c.version, got.raw)
				}
			}
		}
		b.wantSent(1, "a covered range")
		if again := b.get(whole); again.Reused || len(again.Attempts) != 1 || len(b.files(ledgerDir)) != 1 {
			t.Errorf("reuse left a trace: %d attempts, files %v", len(again.Attempts), b.files(ledgerDir))
		}
	})
}

func TestOnlyTheSameTextUnderTheSameSettingsIsReused(t *testing.T) {
	narrow := upTo("2.1.4", "2.1.5")
	for name, c := range map[string]struct {
		change func(b *bed)
		ask    Query
		reused bool
	}{
		"nothing changed": {func(*bed) {}, narrow, true},
		"another host":    {func(*bed) {}, Query{Kind: "claude", Host: "elsewhere", From: "2.1.4", To: "2.1.5"}, true},
		"a version never translated": {func(b *bed) {
			b.seed("claude", "## 2.1.6\n- Newer change\n"+notes)
		}, upTo("2.1.4", "2.1.6"), false},
		"new text for the version": {func(b *bed) {
			b.seed("claude", "## 2.1.5\n- Rewritten body for the same version\n## 2.1.4\n- Fixed the status line\n")
		}, narrow, false},
		"another kind": {func(b *bed) { b.seed("codex", notes) }, Query{Kind: "codex", From: "2.1.4", To: "2.1.5"}, false},
		"another model": {func(b *bed) {
			b.set(func(c *config.ChangelogTranslateCfg) { c.Model = "claude-sonnet-5-5" })
		}, narrow, false},
		"another language": {func(b *bed) { b.set(func(c *config.ChangelogTranslateCfg) { c.Lang = "ja" }) }, narrow, false},
		"another effort":   {func(b *bed) { b.set(func(c *config.ChangelogTranslateCfg) { c.Effort = "high" }) }, narrow, false},
		"another input limit": {func(b *bed) {
			b.set(func(c *config.ChangelogTranslateCfg) { c.MaxInputChars = 5000 })
		}, narrow, false},
	} {
		t.Run(name, func(t *testing.T) {
			onBed(t, func(t *testing.T, b *bed) {
				b.translateWhole()
				c.change(b)
				want := 1
				if !c.reused {
					want = 2
					b.script(good)
					if got := b.get(c.ask); got.Status != "absent" || got.Reused {
						t.Errorf("looking: %s", got.raw)
					}
				}
				if got := b.post(c.ask); got.Reused != c.reused {
					t.Errorf("reused = %v, want %v: %s", got.Reused, c.reused, got.raw)
				}
				b.wantSent(want, name)
				if got := b.get(c.ask); got.Status != "completed" {
					t.Errorf("afterwards: %s", got.raw)
				}
			})
		})
	}
}

func TestAFinishedWiderTranslationCoversAFailedNarrowOne(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		narrow := upTo("2.1.4", "2.1.5")
		b.script(timesOut)
		b.post(narrow)
		if got := b.get(narrow); got.failure() != "failed/timeout/timeout" {
			t.Fatalf("narrow: %s", got.raw)
		}
		b.translateWhole()
		for _, got := range []answer{b.get(narrow), b.post(narrow)} {
			if got.Status != "completed" || !got.Reused {
				t.Errorf("a covered failure: %s", got.raw)
			}
		}
		time.Sleep(2 * time.Hour)
		if got := b.post(narrow); !got.Reused {
			t.Errorf("after its own retry time: %s", got.raw)
		}
		b.wantSent(2, "the covered failure")
	})
}

func TestAJobThatIsNotAWholeTranslationIsNotReused(t *testing.T) {
	texts := []text{{"2.1.5", "- Added widgets for the update window"}, {"2.1.4", "- Fixed the status line"}}
	for name, c := range map[string]struct {
		edit   func(j *job)
		reused bool
	}{
		"whole":                  {func(*job) {}, true},
		"without one section":    {func(j *job) { j.Sections = j.Sections[:1] }, false},
		"that failed":            {func(j *job) { j.Attempts[0].State = "failed" }, false},
		"that was interrupted":   {func(j *job) { j.Attempts[0].State = "interrupted" }, false},
		"without its text noted": {func(j *job) { j.Source = nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			onBed(t, func(t *testing.T, b *bed) {
				b.seed("claude", "## 2.1.6\n- Newer\n"+notes)
				wide := storedJob("wide", time.Minute, append([]text{{"2.1.6", "- Newer"}}, texts...)...)
				wide.Scope = "prompt=2|kind=claude|lang=zh-Hant|model=claude-haiku-5-5|effort=low|max_input_chars=6000"
				wide.Sections[0], wide.Sections[1] = wide.Sections[1], wide.Sections[0]
				c.edit(&wide)
				b.put(wide)
				want := "absent"
				if c.reused {
					want = "completed"
				}
				if got := b.get(whole); got.Status != want || got.Reused != c.reused {
					t.Errorf("want %s: %s", want, got.raw)
				}
			})
		})
	}
}

func TestTheSameContentAskedTogetherIsSentOnce(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxInFlight = 5 })
		release := make(chan struct{})
		b.script(waitsFor(release))
		var all sync.WaitGroup
		for i := range 12 {
			all.Go(func() {
				switch i % 3 {
				case 0:
					b.svc.AutoKick(t.Context(), "claude", "2.1.3", "2.1.5")
				case 1:
					b.svc.Post(t.Context(), whole)
				case 2:
					b.svc.Post(t.Context(), Query{Host: "elsewhere", From: " 2.1.3 ", To: "2.1.5"})
				}
			})
		}
		all.Wait()
		b.wantSent(1, "twelve callers")
		if got := b.post(whole); got.Status != "in_flight" || len(got.Attempts) != 1 || !got.Attempts[0].Sent {
			t.Errorf("while it runs: %s", got.raw)
		}
		narrow := upTo("2.1.4", "2.1.5")
		for _, got := range []answer{b.get(narrow), b.post(narrow)} {
			if got.Status != "in_flight" || got.Error != "" || len(got.Attempts) != 0 || list(got.IncludedVersions) != "[2.1.5]" {
				t.Errorf("a range inside the running one: %s", got.raw)
			}
		}
		b.wantSent(1, "a range inside the running one")
		close(release)
		if got := b.get(narrow); got.Status != "completed" || !got.Reused {
			t.Errorf("once it finished: %s", got.raw)
		}
		if got := b.post(whole); got.Status != "completed" || len(got.Attempts) != 1 {
			t.Errorf("the answer itself: %s", got.raw)
		}
		time.Sleep(3 * time.Hour)
		b.wantSent(1, "hours later")
	})
}

func TestTheFingerprintIsTheOneRustWritesOnDisk(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.seed("claude", "## 2.1.5\n- 新增視窗\n## 2.1.4\n- Fixed the status line\n")
		sum := sha256.Sum256([]byte("prompt=2\nkind=claude\nlang=zh-Hant\nmodel=claude-haiku-5-5\neffort=low\nmax_input_chars=6000\n" +
			"---\n2.1.5\n14\n- 新增視窗\n---\n2.1.4\n23\n- Fixed the status line\n"))
		want := hex.EncodeToString(sum[:])
		if got := b.get(whole); got.Status != "absent" || got.Fingerprint != want || got.Coverage != "full" || list(got.IncludedVersions) != "[2.1.5 2.1.4]" {
			t.Errorf("want %s: %s", want, got.raw)
		}
		b.translateWhole()
		if got := list(b.files(ledgerDir)); got != "["+want+".json]" {
			t.Errorf("files = %s", got)
		}
		if got := b.onDisk(want).Scope; got != "prompt=2|kind=claude|lang=zh-Hant|model=claude-haiku-5-5|effort=low|max_input_chars=6000" {
			t.Errorf("scope = %q", got)
		}
	})
}

func TestOnlyWhatFitsIsSentAndTheRestIsNamed(t *testing.T) {
	for name, c := range map[string]struct {
		limit              uint32
		included, omitted  string
		truncated          bool
		coverage, inPrompt string
	}{
		"half of the first":  {20, "[2.1.5]", "[2.1.4]", true, "partial", "## 2.1.5\n- Added widgets for \n"},
		"only the first":     {59, "[2.1.5]", "[2.1.4]", false, "partial", "## 2.1.5\n- Added widgets for the update window\n"},
		"exactly both":       {60, "[2.1.5 2.1.4]", "[]", false, "full", "## 2.1.4\n- Fixed the status line\n"},
		"zero means one":     {0, "[2.1.5]", "[2.1.4]", true, "partial", "## 2.1.5\n-\n"},
		"first alone, exact": {37, "[2.1.5]", "[2.1.4]", false, "partial", "## 2.1.5\n- Added widgets for the update window\n"},
	} {
		t.Run(name, func(t *testing.T) {
			onBed(t, func(t *testing.T, b *bed) {
				b.set(func(cfg *config.ChangelogTranslateCfg) { cfg.MaxInputChars = c.limit })
				done := b.translateWhole()
				if list(done.IncludedVersions) != c.included || list(done.OmittedVersions) != c.omitted || done.TruncatedInput != c.truncated || done.Coverage != c.coverage {
					t.Errorf("answer: %s", done.raw)
				}
				prompt := b.requests()[0].Prompt
				if _, data, _ := strings.Cut(prompt, "CHANGELOG DATA\n"); !strings.HasSuffix(data, c.inPrompt) {
					t.Errorf("prompt data = %q", data)
				}
			})
		})
	}
	low := limitsOf(config.Config{ChangelogTranslate: config.ChangelogTranslateCfg{Effort: "ultra", Model: "  ", MaxTokens: new(uint32(99_999))}})
	want := limits{
		model: "claude-haiku-5-5", lang: "zh-Hant", effort: "low", endpoint: "https://api.anthropic.com/v1/messages", keyFile: low.keyFile,
		timeoutMS: 1, maxInputChars: 1, maxTokens: 128_000, maxInFlight: 1, maxPerHour: 0, maxAttempts: 3,
	}
	if low != want {
		t.Errorf("limits of an empty section = %+v, want %+v", low, want)
	}
	high := limitsOf(config.Config{ChangelogTranslate: config.ChangelogTranslateCfg{MaxInputChars: 99_999, MaxPerHour: 99_999, MaxAttempts: 99}})
	if high.maxInputChars != 12_000 || high.maxPerHour != 1000 || high.maxAttempts != 8 {
		t.Errorf("limits top out at %+v, want 12000 characters, 1000 an hour and 8 attempts", high)
	}
}

func TestEachLanguageKeepsItsOwnTranslation(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.set(func(c *config.ChangelogTranslateCfg) { c.Lang = "ja" })
		ja := b.translateWhole()
		if p := b.requests()[0].Prompt; !strings.Contains(p, "into Japanese (ja).") || strings.Contains(p, "Traditional Chinese") || ja.Lang != "ja" {
			t.Errorf("prompt %q, language %q", p, ja.Lang)
		}
		b.set(func(c *config.ChangelogTranslateCfg) { c.Lang = "  " })
		hant := b.translateWhole()
		if p := b.requests()[1].Prompt; !strings.Contains(p, "into Traditional Chinese as used in Taiwan (zh-TW). Never use Simplified Chinese characters.") || hant.Lang != "zh-Hant" {
			t.Errorf("prompt %q, language %q", p, hant.Lang)
		}
		b.set(func(c *config.ChangelogTranslateCfg) { c.Lang = "ja" })
		if back := b.post(whole); back.Status != "completed" || back.Fingerprint != ja.Fingerprint || ja.Fingerprint == hant.Fingerprint {
			t.Errorf("back to the first language: %s", back.raw)
		}
		b.wantSent(2, "going back")
		synctest.Wait()
	})
}
