package codexrollout

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func seedNoise(lines, width int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		b.WriteString(noiseLine(width) + "\n")
	}
	return b.String()
}

func readPrompt(ctx context.Context, s *Scanner, path, bot string, limits ScanLimits, prompt, sinceISO string) ReadOutcome {
	since, _ := rstime.ParseRFC3339(sinceISO)
	sent := []string{prompt}
	id := CacheIdentity{BotID: bot, RunID: "run", Since: sinceISO, Boundary: BoundaryKey{Purpose: ScanPurposeInFlightPrompt, PromptHash: PromptHash(sent)}}
	return s.ReadSuffixWith(ctx, path, id, limits, func(line string) bool { return IsTurnPromptCandidate(line, sent, since) })
}

func TestAnObservationInTheSameSecondAsTheNewTurnIsNotContinuedFrom(t *testing.T) {
	ctx := context.Background()
	path := "/tmp/rollout.jsonl"
	limits := scanTestLimits(4096, 1<<30, 4096, 4097)
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(wallMS(t, "2026-10-25T02:00:00Z") + 500)
	scanner := NewScanner(mfs, clk)
	bot := fmt.Sprintf("seed-boundary-%d", testIDSeq.Add(1))
	mfs.writeFile(path, []byte(turnRows("2026-10-25T01:00", "turn-a", "first prompt", "reply A")+seedNoise(400, 1000)))
	if a := readPrompt(ctx, scanner, path, bot, limits, "first prompt", "2026-10-25T01:00:00Z"); !a.HasSuffix {
		t.Fatalf("first turn: %+v", a)
	}
	mfs.appendBytes(path, []byte(turnRows("2026-10-25T02:00", "turn-b", "second prompt", "reply B")))
	clk.Set(wallMS(t, "2026-10-25T02:45:00Z"))
	got := readPrompt(ctx, scanner, path, bot, limits, "second prompt", "2026-10-25T02:00:00Z")
	if total := mfs.lenOf(path); !got.HasSuffix || got.BytesRead < total {
		t.Fatalf("read %d of %d: %+v", got.BytesRead, total, got.Disposition)
	}
	if reply, ok := CodexReplyForTurn(got.Suffix, []string{"second prompt"}, "2026-10-25T02:00:00Z"); !ok || reply != "reply B" {
		t.Fatalf("%q %v", reply, ok)
	}
}

func TestAHooklessTurnContinuesFromTheEarlierTurnAndKeepsAStartWrittenBeforeIt(t *testing.T) {
	ctx := context.Background()
	path := "/tmp/rollout.jsonl"
	limits := scanTestLimits(4096, 1<<30, 4096, 4097)
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(wallMS(t, "2026-10-25T01:30:00Z"))
	scanner := NewScanner(mfs, clk)
	bot := fmt.Sprintf("seed-hookless-%d", testIDSeq.Add(1))
	read := func(s *Scanner, sinceISO string) (ReadOutcome, CacheIdentity) {
		since, _ := rstime.ParseRFC3339(sinceISO)
		id := CacheIdentity{BotID: bot, RunID: "run", Since: sinceISO, Boundary: BoundaryKey{Purpose: ScanPurposeHooklessComplete}}
		return s.ReadSuffixWith(ctx, path, id, limits, func(line string) bool { return IsTaskCompleteCandidate(line, since) }), id
	}
	startedB := nativeEventLine("2026-10-25T01:20:00Z", "task_started", "turn-b", nil)
	mfs.writeFile(path, []byte(turnRows("2026-10-25T01:00", "turn-a", "first prompt", "reply A")+startedB+"\n"+seedNoise(400, 1000)))
	if a, _ := read(scanner, "2026-10-25T01:00:00Z"); !a.HasSuffix {
		t.Fatalf("first turn: %+v", a)
	}
	mfs.appendBytes(path, []byte(nativeEventLine("2026-10-25T02:00:03Z", "task_complete", "turn-b", strPtr("reply B"))+"\n"))
	clk.Set(wallMS(t, "2026-10-25T02:45:00Z"))
	sinceB := "2026-10-25T01:40:00Z"
	got, id := read(scanner, sinceB)
	fresh, _ := read(NewScanner(mfs, portstest.NewFakeClock(1000)), sinceB)
	if !got.HasSuffix || got.Suffix != fresh.Suffix || !strings.HasPrefix(got.Suffix, startedB) {
		t.Fatalf("suffix differs from a fresh scan or lost its start: %d vs %d bytes", len(got.Suffix), len(fresh.Suffix))
	}
	if reply, ok := CodexLatestReplySince(got.Suffix, sinceB); !ok || reply != "reply B" {
		t.Fatalf("%q %v", reply, ok)
	}
	if entry, ok := cachedEntryCopy(scanner.Cache, id); !ok || entry.Prefix.NoMatchEnd == 0 {
		t.Fatalf("the second turn was not continued from the first: %+v %v", entry.Prefix, ok)
	}
}

func TestAContinuationWhoseAnchorNoLongerMatchesFallsBackToAFullScan(t *testing.T) {
	ctx := context.Background()
	path := "/tmp/rollout.jsonl"
	limits := scanTestLimits(4096, 1<<30, 4096, 4097)
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(wallMS(t, "2026-10-25T01:30:00Z"))
	scanner := NewScanner(mfs, clk)
	bot := fmt.Sprintf("seed-anchor-%d", testIDSeq.Add(1))
	mfs.writeFile(path, []byte(turnRows("2026-10-25T01:00", "turn-a", "first prompt", "reply A")+seedNoise(400, 1000)))
	if a := readPrompt(ctx, scanner, path, bot, limits, "first prompt", "2026-10-25T01:00:00Z"); !a.HasSuffix {
		t.Fatalf("first turn: %+v", a)
	}
	before, _ := mfs.StatIdentity(ctx, path)
	mfs.writeFile(path, []byte(seedNoise(700, 777)+turnRows("2026-10-25T02:00", "turn-b", "second prompt", "reply B")))
	after, _ := mfs.StatIdentity(ctx, path)
	if before.Instance != after.Instance || after.Len <= before.Len {
		t.Fatalf("the replacement must keep the file identity and be larger: %+v %+v", before, after)
	}
	clk.Set(wallMS(t, "2026-10-25T02:45:00Z"))
	got := readPrompt(ctx, scanner, path, bot, limits, "second prompt", "2026-10-25T02:00:00Z")
	fresh := readPrompt(ctx, NewScanner(mfs, portstest.NewFakeClock(1000)), path, bot, limits, "second prompt", "2026-10-25T02:00:00Z")
	if !got.HasSuffix || got.Suffix != fresh.Suffix || got.BytesRead < uint64(after.Len) {
		t.Fatalf("read %d of %d, suffix %d vs %d bytes", got.BytesRead, after.Len, len(got.Suffix), len(fresh.Suffix))
	}
	if reply, ok := CodexReplyForTurn(got.Suffix, []string{"second prompt"}, "2026-10-25T02:00:00Z"); !ok || reply != "reply B" {
		t.Fatalf("%q %v", reply, ok)
	}
}
