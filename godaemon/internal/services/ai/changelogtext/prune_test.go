package changelogtext

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	day       = 24 * time.Hour
	longAgo   = 35 * day
	whileBack = 2 * time.Hour
)

type text struct{ version, body string }

func storedJob(name string, age time.Duration, texts ...text) job {
	at, end, model := in(-age), "end_turn", "fixture-model"
	j := job{
		Fingerprint: bodyHash(name), Status: "completed", Coverage: "full", Lang: "zh-Hant", Scope: "fixture-scope", OmittedVersions: []string{},
		Summary: []string{"一", "二", "三"},
		Attempts: []attempt{{
			ID: "attempt-" + name, StartedAt: at, FinishedAt: &at, State: "completed", RequestedModel: model, Model: &model, StopReason: &end, Sent: true,
		}},
	}
	for _, x := range texts {
		j.Sections = append(j.Sections, outSection{Version: x.version, Body: "譯 " + x.body})
		j.Source = append(j.Source, sourceHash{Version: x.version, Hash: bodyHash(x.body)})
		j.IncludedVersions = append(j.IncludedVersions, x.version)
	}
	return j
}

func (b *bed) put(jobs ...job) {
	b.t.Helper()
	for _, j := range jobs {
		if err := b.svc.store().save(b.t.Context(), b.svc.store().path(j.Fingerprint), j); err != nil {
			b.t.Fatal(err)
		}
	}
}

func (b *bed) hot(name string) bool {
	_, err := os.Stat(b.svc.store().path(bodyHash(name)))
	return err == nil
}

func (b *bed) archived(name string) job {
	b.t.Helper()
	raw, err := os.ReadFile(b.svc.store().archivePath(bodyHash(name)))
	if err != nil {
		b.t.Fatal(err)
	}
	var j job
	if err := json.Unmarshal(raw, &j); err != nil {
		b.t.Fatal(err)
	}
	return j
}

func (b *bed) clean() {
	b.svc.prune(b.t.Context())
	synctest.Wait()
}

var one = text{"2.1.5", "body"}

func TestAnExpiredTranslationMovesToTheArchiveAndIsStillFree(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		done := b.translateWhole()
		before := fmt.Sprint(b.svc.API.Ledger.Snapshot(20))
		kept := b.onDisk(done.Fingerprint)
		time.Sleep(30*day - time.Second)
		b.clean()
		if len(b.files(ledgerDir)) != 1 || len(b.files(archiveDir)) != 0 {
			t.Fatal("removed before thirty days")
		}
		time.Sleep(2 * time.Second)
		b.clean()
		if len(b.files(ledgerDir)) != 0 || list(b.files(archiveDir)) != "["+done.Fingerprint+".json]" {
			t.Fatalf("after thirty days: hot %v, archive %v", b.files(ledgerDir), b.files(archiveDir))
		}
		if got := fmt.Sprint(b.svc.API.Ledger.Snapshot(20)); got != before {
			t.Errorf("cleaning changed the usage ledger: %s", got)
		}
		path := b.svc.store().archivePath(done.Fingerprint)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var moved job
		if err := json.Unmarshal(raw, &moved); err != nil || fmt.Sprint(jsonOf(moved)) != fmt.Sprint(jsonOf(*kept)) {
			t.Errorf("archived %s (%v)\nwant %s", jsonOf(moved), err, jsonOf(*kept))
		}
		for p, want := range map[string]fs.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
			if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
				t.Errorf("%s: want %v (%v)", filepath.Base(p), want, err)
			}
		}
		for range 2 {
			if got := b.post(whole); got.Status != "completed" || got.Reused || len(got.Attempts) != 1 {
				t.Errorf("the same range: %s", got.raw)
			}
			if got := b.post(upTo("2.1.4", "2.1.5")); got.Status != "completed" || !got.Reused {
				t.Errorf("a range inside it: %s", got.raw)
			}
			b.restart()
		}
		b.wantSent(1, "long after it expired")
	})
}

func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestCleaningLeavesEverythingUnfinishedOrUnclearAlone(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		edited := func(name string, age time.Duration, edit func(j *job, a *attempt)) job {
			j := storedJob(name, age, one)
			edit(&j, &j.Attempts[0])
			return j
		}
		jobs := map[string]job{}
		for _, state := range []string{"reserved", "in_flight", "failed", "interrupted", "future_state"} {
			jobs[state] = edited(state, longAgo, func(j *job, a *attempt) { a.State = state })
		}
		add := func(name string, age time.Duration, edit func(j *job, a *attempt)) {
			jobs[name] = edited(name, age, edit)
		}
		add("no end", longAgo, func(_ *job, a *attempt) { a.FinishedAt = nil })
		add("unreadable start", longAgo, func(_ *job, a *attempt) { a.StartedAt = "invalid" })
		add("unreadable end", longAgo, func(_ *job, a *attempt) { a.FinishedAt = new("invalid") })
		add("ended before it began", longAgo, func(_ *job, a *attempt) { a.FinishedAt = new(in(-longAgo - time.Minute)) })
		add("began in the future", -time.Hour, func(_ *job, a *attempt) { a.FinishedAt = new(in(time.Hour + time.Second)) })
		add("may be retried later", longAgo, func(_ *job, a *attempt) { a.RetryAfter = new(in(time.Minute)) })
		add("unreadable retry", longAgo, func(_ *job, a *attempt) { a.RetryAfter = new("invalid") })
		add("an unknown earlier attempt", longAgo, func(j *job, a *attempt) {
			old := *a
			old.ID, old.State = "earlier", "future_state"
			j.Attempts = slices.Insert(j.Attempts, 0, old)
		})
		add("a recent earlier attempt", longAgo, func(j *job, a *attempt) {
			old := storedJob("recent", 5*time.Minute, one).Attempts[0]
			j.Attempts = slices.Insert(j.Attempts, 0, old)
		})
		add("twenty nine days", 29*day, func(*job, *attempt) {})
		for _, j := range jobs {
			b.put(j)
		}
		b.put(edited("expired", longAgo, func(_ *job, a *attempt) { a.RetryAfter = new(in(-30 * time.Minute)) }))

		raw := map[string][]byte{"not json": []byte("not json")}
		var fields map[string]any
		if err := json.Unmarshal([]byte(jsonOf(storedJob("a field of the future", longAgo, one))), &fields); err != nil {
			t.Fatal(err)
		}
		fields["future_field"] = true
		raw["a field of the future"] = []byte(jsonOf(fields))
		for i, fp := range []string{"../x", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64), strings.Repeat("g", 64)} {
			bad := storedJob("bad", longAgo, one)
			bad.Fingerprint = fp
			raw[fmt.Sprint("a bad fingerprint ", i)] = []byte(jsonOf(bad))
		}
		for name, content := range raw {
			if err := os.WriteFile(b.svc.store().path(bodyHash(name)), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		odd := storedJob("odd", longAgo, one)
		odd.Fingerprint = strings.Repeat("G", 64)
		if err := os.WriteFile(filepath.Join(b.svc.store().hot(), odd.Fingerprint+".json"), []byte(jsonOf(odd)), 0o600); err != nil {
			t.Fatal(err)
		}
		status := storedJob("status only", longAgo, one)
		status.Status = "failed"
		if err := os.WriteFile(b.svc.store().path(status.Fingerprint), []byte(jsonOf(status)), 0o600); err != nil {
			t.Fatal(err)
		}

		b.clean()

		for name := range jobs {
			if !b.hot(name) {
				t.Errorf("%s was removed", name)
			}
		}
		for name, want := range raw {
			if got, err := os.ReadFile(b.svc.store().path(bodyHash(name))); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s was changed (%v)", name, err)
			}
		}
		if !b.hot("status only") || !slices.Contains(b.files(ledgerDir), odd.Fingerprint+".json") {
			t.Error("a file with an odd name or status was removed")
		}
		if b.hot("expired") || list(b.files(archiveDir)) != "["+bodyHash("expired")+".json]" {
			t.Errorf("only the expired one goes: archive %v", b.files(archiveDir))
		}
	})
}

func TestCleaningComparesTimesNotText(t *testing.T) {
	now, _ := time.Parse(time.RFC3339Nano, "2026-10-24T12:00:00.500Z")
	limit := now.Add(-time.Hour)
	at := func(start, end string, retry *string) attempt {
		return attempt{State: "completed", StartedAt: start, FinishedAt: &end, RetryAfter: retry}
	}
	for retry, want := range map[string]bool{
		"2026-10-24T12:00:00Z": true, "2026-10-24T12:00:00.000Z": true, "2026-10-24T12:00:00.500Z": false,
		"2026-10-24T12:00:00.750Z": false, "2026-10-24T12:00:01Z": false, "invalid": false,
	} {
		if got := finishedBefore(at("2026-10-24T10:59:00Z", "2026-10-24T10:59:01.000Z", &retry), limit, now); got != want {
			t.Errorf("retry after %s: %v, want %v", retry, got, want)
		}
	}
	for moment, want := range map[string]bool{
		"2026-10-24T11:00:00Z": true, "2026-10-24T11:00:00.000Z": true, "2026-10-24T11:00:00.500Z": false, "2026-10-24T11:00:00.750Z": false,
	} {
		if got := finishedBefore(at(moment, moment, nil), limit, now); got != want {
			t.Errorf("started %s: %v, want %v", moment, got, want)
		}
		if got := finishedBefore(at("2026-10-24T10:59:00Z", moment, nil), limit, now); got != want {
			t.Errorf("finished %s: %v, want %v", moment, got, want)
		}
	}
}

func TestOnlyTheOldestCoveredTranslationsBeyondAHundredGo(t *testing.T) {
	a, bb, c := text{"v1", "a"}, text{"v2", "b"}, text{"v3", "c"}
	onBed(t, func(t *testing.T, b *bed) {
		for i := range 99 {
			b.put(storedJob(fmt.Sprintf("small-%03d", i), whileBack+time.Duration(i)*time.Second, a))
		}
		b.put(storedJob("top", 30*time.Second, a, bb, c), storedJob("middle", whileBack+5000*time.Second, a, bb))
		b.clean()
		if got := b.files(ledgerDir); len(got) != 101 {
			t.Fatalf("a hundred covered ones are kept, got %d files", len(got))
		}
		for i := 99; i < 102; i++ {
			b.put(storedJob(fmt.Sprintf("small-%03d", i), whileBack+time.Duration(i)*time.Second, a))
		}
		b.clean()
		for name, want := range map[string]bool{"top": true, "middle": false, "small-101": false, "small-100": false, "small-099": true, "small-000": true} {
			if b.hot(name) != want {
				t.Errorf("%s is there: %v, want %v", name, !want, want)
			}
		}
		if got := b.files(archiveDir); len(got) != 3 || len(b.archived("middle").Sections) != 2 {
			t.Errorf("archive = %v", got)
		}
	})
}

func TestACoveringTranslationMustReallyCover(t *testing.T) {
	now := time.Now()
	a, bb := text{"v1", "a"}, text{"v2", "b"}
	narrow := storedJob("narrow", whileBack, a)
	for name, c := range map[string]struct {
		edit func(j *job)
		want bool
	}{
		"wider":                   {func(*job) {}, true},
		"of another setting":      {func(j *job) { j.Scope = "different" }, false},
		"of other text":           {func(j *job) { j.Source[0].Hash = bodyHash("changed") }, false},
		"with an empty body":      {func(j *job) { j.Sections[0].Body = " " }, false},
		"without the section":     {func(j *job) { j.Sections = j.Sections[1:] }, false},
		"still running":           {func(j *job) { j.Attempts[0].State = "in_flight" }, false},
		"marked unfinished":       {func(j *job) { j.Status = "failed" }, false},
		"itself":                  {func(j *job) { j.Fingerprint = narrow.Fingerprint }, false},
		"as wide, written twice":  {func(j *job) { j.Source[1] = j.Source[0] }, false},
		"from before the setting": {func(j *job) { j.Scope = "" }, false},
	} {
		wide := storedJob("wide", whileBack, a, bb)
		c.edit(&wide)
		if got := strictlyCovered(narrow, wide); got != c.want {
			t.Errorf("a translation %s covers: %v, want %v", name, got, c.want)
		}
	}
	middle, top := storedJob("middle", whileBack, a, bb), storedJob("top", time.Minute, a, bb, text{"v3", "c"})
	for _, first := range [][]job{{middle, top}, {top, middle}} {
		jobs := first
		for i := range 100 {
			jobs = append(jobs, storedJob(fmt.Sprint("s", i), whileBack, a))
		}
		if got := planPrune(jobs, now); len(got) != 1 || got[0].witness != top.Fingerprint {
			t.Errorf("want one removal vouched for by the widest: %v", got)
		}
	}
	old, gone := narrow, storedJob("gone", longAgo, a, bb)
	old.Scope = ""
	nameless := storedJob("nameless", whileBack, a, bb)
	nameless.Scope = ""
	if strictlyCovered(old, nameless) {
		t.Error("jobs without a setting cover each other")
	}
	many := []job{gone}
	for i := range 150 {
		many = append(many, storedJob(fmt.Sprint("n", i), whileBack, a))
	}
	if got := planPrune(many, now); len(got) != 1 || got[0] != (pruneItem{fp: gone.Fingerprint}) {
		t.Errorf("a translation about to go vouched for others: %d removals", len(got))
	}
}

func TestARemovalPlannedEarlierIsCheckedAgain(t *testing.T) {
	a, bb := text{"v1", "a"}, text{"v2", "b"}
	onBed(t, func(t *testing.T, b *bed) {
		apply := func(it pruneItem) {
			b.svc.pruneOne(t.Context(), b.svc.store(), it, time.Now())
		}
		old := storedJob("old", longAgo, one)
		planned := planPrune([]job{old}, time.Now())
		if len(planned) != 1 {
			t.Fatalf("plan = %v", planned)
		}
		next := old.Attempts[0]
		next.ID, next.State, next.StartedAt, next.FinishedAt = "again", "reserved", in(0), nil
		busy := old
		busy.Attempts = append(slices.Clone(old.Attempts), next)
		b.put(busy)
		apply(planned[0])
		if !b.hot("old") {
			t.Error("a job reserved since then was removed")
		}
		fresh := storedJob("old", whileBack, one)
		b.put(fresh)
		apply(planned[0])
		if !b.hot("old") {
			t.Error("a job finished again since then was removed")
		}

		pair := pruneItem{fp: bodyHash("narrow"), witness: bodyHash("wide")}
		wide := storedJob("wide", whileBack, a, bb)
		b.put(storedJob("narrow", whileBack, a))
		apply(pair)
		if !b.hot("narrow") {
			t.Error("removed although the wider one is gone")
		}
		running := wide
		running.Attempts = slices.Clone(wide.Attempts)
		running.Attempts[0].State = "in_flight"
		b.put(running)
		apply(pair)
		if !b.hot("narrow") {
			t.Error("removed although the wider one is being redone")
		}
		b.put(wide)
		again := storedJob("narrow", whileBack, a)
		again.Attempts = append(again.Attempts, next)
		b.put(again)
		apply(pair)
		if !b.hot("narrow") {
			t.Error("removed although it is being redone")
		}
		b.put(storedJob("narrow", whileBack, a))
		apply(pair)
		if b.hot("narrow") || !b.hot("wide") || len(b.archived("narrow").Attempts) != 1 {
			t.Error("a covered one was not moved")
		}
	})
}

func TestTheArchiveOnlyEverGrows(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		gone := func(why string) {
			t.Helper()
			b.clean()
			if b.hot("job") {
				t.Errorf("%s: still there", why)
			}
		}
		stays := func(why string) {
			t.Helper()
			b.clean()
			if !b.hot("job") {
				t.Errorf("%s: removed", why)
			}
		}
		archive := b.svc.store().archivePath(bodyHash("job"))
		read := func(p string) string {
			t.Helper()
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		write := func(p, s string) {
			t.Helper()
			if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		first := storedJob("job", longAgo, one)
		b.put(first)
		gone("first time")
		b.put(first)
		gone("the same again")
		if got := b.archived("job"); len(got.Attempts) != 1 {
			t.Errorf("the same attempt was added twice: %s", jsonOf(got))
		}
		second := storedJob("job", longAgo, one)
		second.Attempts[0].ID = "second"
		b.put(second)
		gone("another attempt")
		both := b.archived("job")
		if len(both.Attempts) != 2 || both.Attempts[0].ID != "attempt-job" || both.Attempts[1].ID != "second" {
			t.Errorf("merged attempts: %s", jsonOf(both))
		}

		kept := read(archive)
		conflict := storedJob("job", longAgo, one)
		conflict.Attempts[0].Sent = false
		b.put(conflict)
		stays("an attempt told differently")
		if read(archive) != kept {
			t.Error("the archive was changed by a conflict")
		}
		names := b.files(archiveDir)
		if len(names) != 2 {
			t.Fatalf("archive = %v, want the conflict beside it", names)
		}
		i := slices.IndexFunc(names, func(n string) bool { return strings.HasSuffix(n, ".conflict.json") })
		beside := filepath.Join(b.svc.store().archive(), names[i])
		aside := read(beside)
		var saved job
		if err := json.Unmarshal([]byte(aside), &saved); err != nil || jsonOf(saved.Attempts) != jsonOf(conflict.Attempts) || len(saved.Sections)+len(saved.Summary)+len(saved.Source) != 0 {
			t.Errorf("conflict file = %s (%v)", aside, err)
		}
		if names[i] != bodyHash("job")+"."+bodyHash(aside)+".conflict.json" {
			t.Errorf("conflict file is named %s", names[i])
		}
		stays("the same conflict")
		write(beside, "unrelated bytes")
		stays("a conflict file with other bytes")
		if read(beside) != "unrelated bytes" || len(b.files(archiveDir)) != 2 {
			t.Error("the conflict file was overwritten")
		}

		for name, content := range map[string]string{
			"a field of the future": strings.Replace(kept, "{", `{"unknown_future_field":"future",`, 1), "not json": "not json",
		} {
			write(archive, content)
			b.put(first)
			stays("an archive with " + name)
			if read(archive) != content {
				t.Errorf("an archive with %s was changed", name)
			}
		}

		write(archive, kept)
		b.svc.Files = &brokenDisk{LocalFS: b.svc.Files}
		stays("an archive that cannot be written")
		if read(archive) != kept {
			t.Error("the archive was lost with a failed write")
		}
		gone("once the disk works")
	})
}

func TestAJobThatCannotBeUnlinkedStillAnswers(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	onBed(t, func(t *testing.T, b *bed) {
		b.translateWhole()
		time.Sleep(longAgo)
		dir := b.svc.store().hot()
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		b.clean()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if len(b.files(ledgerDir)) != 1 {
			t.Fatal("the folder was not protected")
		}
		if got := b.post(whole); got.Status != "completed" || len(got.Attempts) != 1 {
			t.Errorf("got %s", got.raw)
		}
		b.wantSent(1, "with the job in both places")
	})
}

func TestHundredsOfExpiredJobsAllGoWhileRequestsAreServed(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxPerHour = 1 })
		for i := range 205 {
			b.put(storedJob(fmt.Sprint("batch-", i), longAgo, one))
		}
		b.script(good)
		b.read(b.svc.Post(t.Context(), whole))
		if got := b.get(whole); got.Status != "completed" {
			t.Errorf("while cleaning: %s", got.raw)
		}
		if hot, cold := len(b.files(ledgerDir)), len(b.files(archiveDir)); hot != 1 || cold != 205 {
			t.Errorf("%d jobs left and %d archived, want 1 and 205", hot, cold)
		}
	})
}
