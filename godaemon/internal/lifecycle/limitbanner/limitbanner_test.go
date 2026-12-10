package limitbanner

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

//go:embed testdata/codex_fork_replay.txt
var forkReplay string

func TestAReplayedBannerUnderANewerStatusLineWithHeadroomIsNotALimitHit(t *testing.T) {
	if !StatusLineSaysHeadroom(forkReplay) {
		t.Fatal("headroom")
	}
}

func TestTheStatusLineOnlyWinsWhenItIsNewerAndHasHeadroom(t *testing.T) {
	if StatusLineSaysHeadroom(strings.ReplaceAll(forkReplay, "5h 82% left", "5h 0% left")) {
		t.Fatal("5h 見底")
	}
	if StatusLineSaysHeadroom(strings.ReplaceAll(forkReplay, "weekly 97% left", "weekly 0% left")) {
		t.Fatal("weekly 見底")
	}
	statusFirst := "  gpt-5.6-sol medium · ~/p · 5h 82% left · weekly 97% left\n\n■ You've hit your usage limit. … try again at 6:43 PM.\n"
	if StatusLineSaysHeadroom(statusFirst) {
		t.Fatal("狀態列在橫幅之前＝比較舊")
	}
	if StatusLineSaysHeadroom("■ You've hit your usage limit. … try again at 6:43 PM.\n") {
		t.Fatal("沒有狀態列")
	}
}

func TestBannersOnTheFirstReadAreHistoryAndOnlyANewOccurrenceCounts(t *testing.T) {
	tb := NewTable()
	run := "run-fork-replay-test"
	banner := "You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2026 6:43 PM."
	banners := []string{banner}
	first := fmt.Sprintf("■ %s\n\n› Ask Codex to do anything\n", banner)
	if got := tb.Sighting(run, first, banner, banners); got != FirstRead {
		t.Fatalf("第一次讀到＝重播／啟動前就在: %v", got)
	}
	if got := tb.Sighting(run, first, banner, banners); got != Old {
		t.Fatalf("畫面沒變，還是舊的: %v", got)
	}
	again := fmt.Sprintf("%s\n› 繼續\n\n■ %s\n", first, banner)
	if got := tb.Sighting(run, again, banner, banners); got != New {
		t.Fatalf("同一句又印一次＝真的又撞到: %v", got)
	}
	if got := tb.Sighting(run, "› 繼續\n", banner, banners); got != Old {
		t.Fatalf("捲出畫面次數變少，不是新撞到: %v", got)
	}
	wrapped := "■ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2026\n6:43 PM.\n"
	if got := bannerCount(wrapped, bannerKey(banner)); got != 1 {
		t.Fatalf("wrapped count %d", got)
	}
}

func TestTheTerminalFallbackDoesNotReviveAReplayedBanner(t *testing.T) {
	tb := NewTable()
	var banner string
	for _, l := range strings.Split(forkReplay, "\n") {
		if strings.Contains(l, "hit your usage limit") {
			banner = strings.TrimPrefix(l, "■ ")
			break
		}
	}
	hits := []string{banner}
	if got, ok := tb.FallbackHit("run-fallback-headroom", forkReplay, hits, hits); ok {
		t.Fatalf("headroom: %q", got)
	}
	noStatus := fmt.Sprintf("■ %s\n\n› Ask Codex to do anything\n", banner)
	run := "run-fallback-seen"
	if got := tb.Sighting(run, noStatus, banner, hits); got != FirstRead {
		t.Fatalf("sighting %v", got)
	}
	if got, ok := tb.FallbackHit(run, noStatus, hits, hits); ok {
		t.Fatalf("擷取記過、次數沒變: %q", got)
	}
	again := fmt.Sprintf("%s\n› 繼續\n\n■ %s\n", noStatus, banner)
	if got, ok := tb.FallbackHit(run, again, hits, hits); !ok || got != banner {
		t.Fatalf("又印了一次＝真的撞到: %q %v", got, ok)
	}
	if got, ok := tb.FallbackHit("run-fallback-unknown", noStatus, hits, hits); !ok || got != banner {
		t.Fatalf("unknown: %q %v", got, ok)
	}
}

func TestPruneKeepsOnlyActiveRuns(t *testing.T) {
	m := map[string]int{"a": 1, "b": 1}
	prune(m, []string{"a"})
	if keys := slices.Collect(maps.Keys(m)); !slices.Equal(keys, []string{"a"}) {
		t.Fatalf("keys %v", keys)
	}
}

func TestManyRunsDoNotMakeAKnownBannerLookNew(t *testing.T) {
	tb := NewTable()
	banner := "You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2026 6:43 PM."
	banners := []string{banner}
	scr := fmt.Sprintf("■ %s\n", banner)
	if got := tb.Sighting("lb-keep-old", scr, banner, banners); got != FirstRead {
		t.Fatalf("first %v", got)
	}
	for i := range 600 {
		tb.Sighting(fmt.Sprintf("lb-filler-%d", i), "", banner, banners)
	}
	if got := tb.Sighting("lb-keep-old", scr, banner, banners); got != Old {
		t.Fatalf("表變大也不能把已知的橫幅變成 FirstRead: %v", got)
	}
}

func TestASpendLimitIsNotClearedByHeadroomButAUsageBannerIs(t *testing.T) {
	tb := NewTable()
	spend := "ERROR: Your API project has reached its spend limit."
	scr := "■ You've hit your usage limit. Try again at 6:43 PM.\n■ Your API project has reached its spend limit.\n\n  gpt-6-sol medium · ~/p · 5h 82% left · weekly 97% left\n"
	if !StatusLineSaysHeadroom(scr) {
		t.Fatal("headroom")
	}
	hits := []string{spend}
	if got, ok := tb.FallbackHit("run-spend-headroom", scr, hits, hits); !ok || got != spend {
		t.Fatalf("spend: %q %v", got, ok)
	}
	usage := []string{"ERROR: You've hit your usage limit. Try again at 6:43 PM."}
	if got, ok := tb.FallbackHit("run-usage-headroom", scr, usage, usage); ok {
		t.Fatalf("usage: %q", got)
	}
}

func TestAFirstReadDuringAnInFlightTurnIsNotHistory(t *testing.T) {
	if !IsHistory(FirstRead, false) {
		t.Fatal("run 剛起來那一下沒有回合＝重播")
	}
	if IsHistory(FirstRead, true) {
		t.Fatal("有回合在飛＝真的撞到")
	}
	if !IsHistory(Old, true) {
		t.Fatal("old")
	}
	if IsHistory(New, false) {
		t.Fatal("new")
	}
}
