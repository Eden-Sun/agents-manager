package c1

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
)

const (
	translationFixtureContent = "Hello there, this message needs a translation."
	latestTranslationAt       = "2026-01-01T03:00:00.000Z"
	failedTranslationAt       = "2026-01-01T02:00:00.000Z"
	translationCacheFixture   = `{"translation":"測試譯文","model":"m","prompt_version":"4","translated_at":"2026-01-01T03:00:00.000Z","message_id":"m1","bot_id":"root","project_id":"p1","cost_usd":0.00018899999999999999,"jev_prob":0.9100000000000001,"attempt_log":[{"model":"a","cost_usd":1e-6,"jev_prob":0.12345678901234567,"text":"舊譯文","checks":{"score":0.9100000000000001}},{"model":"m","cost_usd":0.000188,"same_as_final":true}]}`
	rustLatestTranslation     = `{"at":"2026-01-01T03:00:00.000Z","attempts":[{"checks":{"score":0.91},"cost_usd":1e-6,"has_text":true,"jev_prob":0.12345678901234568,"model":"a"},{"cost_usd":0.000188,"model":"m","same_as_final":true}],"bot_id":"root","check_failed":false,"cost_usd":0.000189,"effort":null,"jev_prob":0.91,"local_checks":null,"low_confidence":false,"message_id":"m1","model":"m","notes":[],"project_id":"p1","prompt_version":"4","reject_detail":null,"rejected":null,"retried":true,"source":"","status":"done","translation":"測試譯文"}`
	rustFailedTranslation     = `{"at":"2026-01-01T02:00:00.000Z","attempts":[],"bot_id":null,"check_failed":true,"cost_usd":0.000021,"effort":null,"jev_prob":null,"local_checks":null,"low_confidence":false,"message_id":"m-fail","model":"m","notes":[],"project_id":"p2","prompt_version":"4","reject_detail":null,"rejected":"untranslated","retried":false,"source":"","status":"rejected","translation":""}`
	rustOlderTranslation      = `{"at":"2026-01-01T01:00:00.000Z","attempts":[],"bot_id":null,"check_failed":false,"cost_usd":null,"effort":null,"jev_prob":-0.0,"local_checks":null,"low_confidence":false,"message_id":"m-old","model":"m","notes":[],"project_id":"p1","prompt_version":"4","reject_detail":null,"rejected":null,"retried":false,"source":"","status":"done","translation":"較早譯文"}`
)

func TestTranslateRecordsMatchRustCacheJSON(t *testing.T) {
	dir, sp, h := serve(t, "other")
	writeCache(t, dir, "m1", translationFixtureContent, translationCacheFixture)
	writeCache(t, dir, "m-fail", "fixture failed", `{"translation":"","model":"m","prompt_version":"4","rejected_at":"2026-01-01T02:00:00.000Z","message_id":"m-fail","project_id":"p2","rejected":"untranslated","cost_usd":2.1000000000000002e-05}`)
	writeCache(t, dir, "m-old", "fixture older", `{"translation":"較早譯文","model":"m","prompt_version":"4","translated_at":"2026-01-01T01:00:00.000Z","message_id":"m-old","project_id":"p1","jev_prob":-0.0}`)
	all := []string{rustLatestTranslation, rustFailedTranslation, rustOlderTranslation}
	for _, c := range []struct {
		name, query string
		next        string
		records     []string
	}{
		{"default", "", "", all},
		{"one", "?limit=1", latestTranslationAt, all[:1]},
		{"two", "?limit=2", failedTranslationAt, all[:2]},
		{"maximum", "?limit=200", "", all},
		{"zero", "?limit=0", latestTranslationAt, all[:1]},
		{"before", "?before=" + latestTranslationAt, "", all[1:]},
		{"before_page", "?limit=1&before=" + latestTranslationAt, failedTranslationAt, all[1:2]},
		{"project_with_two", "?project_id=p1", "", []string{rustLatestTranslation, rustOlderTranslation}},
		{"project_with_one", "?project_id=p2", "", all[1:2]},
		{"retried", "?filter=retried", "", all[:1]},
		{"rejected", "?filter=rejected", "", all[1:2]},
		{"failed", "?filter=failed", "", all[1:2]},
		{"unknown_filter", "?filter=unknown", "", all},
		{"combined", "?project_id=p1&limit=1&before=" + latestTranslationAt + "&filter=unknown", "", all[2:]},
	} {
		t.Run(c.name, func(t *testing.T) {
			next := "null"
			if c.next != "" {
				next = `"` + c.next + `"`
			}
			want := `{"next_before":` + next + `,"records":[` + strings.Join(c.records, ",") + `]}`
			rec := get(h, "/api/translate-records"+c.query, user)
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Fatalf("Rust body mismatch, status %d\n got %s\nwant %s", rec.Code, rec.Body.String(), want)
			}
		})
	}
	if len(sp.Seen()) != 0 {
		t.Fatal("translation records must be served by Go")
	}
}

func TestMessageTranslateRecordMatchesRustCacheJSON(t *testing.T) {
	dir, sp, h := serve(t, "other")
	writeCache(t, dir, "m1", translationFixtureContent, translationCacheFixture)
	const want = `{"message_id":"m1","record":{"at":"2026-01-01T03:00:00.000Z","attempts":[{"checks":{"score":0.91},"cost_usd":1e-6,"has_text":true,"jev_prob":0.12345678901234568,"model":"a","text":"舊譯文"},{"cost_usd":0.000188,"model":"m","same_as_final":true}],"bot_id":"root","check_failed":false,"cost_usd":0.000189,"effort":null,"jev_prob":0.91,"local_checks":{"japanese_output":false,"markdown_structure":false,"partially_untranslated":false,"untranslated":false},"low_confidence":false,"message_id":"m1","model":"m","notes":[],"project_id":"p1","prompt_version":"4","reject_detail":null,"rejected":null,"retried":true,"source":"Hello there, this message needs a translation.","status":"done","translation":"測試譯文"}}`
	rec := get(h, "/api/messages/m1/translate-record", user)
	if rec.Code != http.StatusOK || rec.Body.String() != want || len(sp.Seen()) != 0 {
		t.Fatalf("Rust body mismatch, status %d, proxied %d\n got %s\nwant %s", rec.Code, len(sp.Seen()), rec.Body.String(), want)
	}
}

func TestTranslateRecordUsesRustLongDecimals(t *testing.T) {
	dir, _, h := serve(t, "other")
	for _, tc := range []struct{ raw, want string }{
		{"0.00048699999999999997", "0.000487"},
		{"0.0004890000000000001", "0.0004890000000000001"},
		{"0.00023500000000000002", "0.000235"},
		{"0.0007819999999999999", "0.0007819999999999999"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			writeCache(t, dir, "m1", translationFixtureContent, `{"translation":"測試譯文","model":"","prompt_version":"4","cost_usd":`+tc.raw+`,"attempt_log":[{"model":"fixture","cost_usd":`+tc.raw+`,"checks":{"seq":9007199254740993,"empty":""}}]}`)
			rec := get(h, "/api/messages/m1/translate-record", user)
			if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `"cost_usd":`+tc.want+`,`) != 2 || !strings.Contains(rec.Body.String(), `"seq":9007199254740993`) {
				t.Fatalf("Rust stored-number mismatch: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestTranslationBatchesKeepFullSortOrder(t *testing.T) {
	dir, _, h := serve(t, "other")
	cache := filepath.Join(dir, msgtranslate.CacheDir)
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-01T01:00:00.000Z"
	const old = "2026-01-01T10:00:00+10:00"
	timestamps := []string{old, at, at, old, at, old, "2026-01-01T05"}
	for i := range timestamps {
		path := msgtranslate.CachePath(dir, fmt.Sprintf("m%d", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	names := nativeCacheNames(t, cache)
	for i, ts := range timestamps {
		id := fmt.Sprintf("m%d", i)
		body := fmt.Sprintf(`{"translation":"較早譯文","model":"m","prompt_version":"4","translated_at":"%s","message_id":"%s","project_id":"p1","jev_prob":-0.0}`, ts, id)
		if err := os.WriteFile(filepath.Join(cache, names[i]), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if i < 3 {
			continue
		}
		want := `{"next_before":"` + at + `","records":[` + strings.ReplaceAll(rustOlderTranslation, "m-old", "m1") + "," + strings.ReplaceAll(rustOlderTranslation, "m-old", "m2") + "]}"
		rec := get(h, "/api/translate-records?limit=2", user)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("after %s: got %s, want %s", id, rec.Body.String(), want)
		}
	}
}

func nativeCacheNames(t *testing.T, dir string) []string {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestTranslateRecordsKeepRustDirectoryOrderAcrossTimestampTies(t *testing.T) {
	dir, sp, h := serve(t, "other")
	cache := filepath.Join(dir, msgtranslate.CacheDir)
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		for _, group := range []struct{ prefix, at string }{{"new", latestTranslationAt}, {"old", failedTranslationAt}} {
			id := fmt.Sprintf("%s-%02d", group.prefix, (i*7)%12)
			body := fmt.Sprintf(`{"translation":"測試譯文","model":"m","prompt_version":"4","translated_at":%q,"message_id":%q}`, group.at, id)
			if err := os.WriteFile(filepath.Join(cache, id+".json"), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	var newer, older []string
	for _, file := range nativeCacheNames(t, cache) {
		id := strings.TrimSuffix(file, ".json")
		if strings.HasPrefix(id, "new-") {
			newer = append(newer, id)
		} else {
			older = append(older, id)
		}
	}
	for _, tc := range []struct {
		name, query string
		want        []string
		next        any
	}{
		{"all", "", append(slices.Clone(newer), older...), nil},
		{"limit_cuts_through_ties", "?limit=3", newer[:3], latestTranslationAt},
		{"before_excludes_whole_tie", "?limit=3&before=" + url.QueryEscape("2026-01-01T04:00:00+01:00"), older[:3], failedTranslationAt},
		{"before_oldest_tie", "?before=" + failedTranslationAt, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := get(h, "/api/translate-records"+tc.query, user)
			if page.Code != http.StatusOK {
				t.Fatalf("status %d, body %s", page.Code, page.Body.String())
			}
			if got := recordIDs(t, page); !slices.Equal(got, tc.want) {
				t.Fatalf("records = %v, want %v", got, tc.want)
			}
			if got := decode(t, page)["next_before"]; got != tc.next {
				t.Fatalf("next_before = %v, want %v", got, tc.next)
			}
		})
	}
	if len(sp.Seen()) != 0 {
		t.Fatal("translation records must be served by Go")
	}
}
