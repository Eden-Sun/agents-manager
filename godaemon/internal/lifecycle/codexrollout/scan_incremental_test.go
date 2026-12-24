package codexrollout

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func wallMS(t *testing.T, iso string) int64 {
	t.Helper()
	at, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		t.Fatal(err)
	}
	return at.UnixMilli()
}

func turnRows(day, id, prompt, reply string) string {
	return strings.Join([]string{
		nativeEventLine(day+":01Z", "task_started", id, nil),
		rolloutUserMsg(day+":02Z", prompt),
		nativeEventLine(day+":03Z", "task_complete", id, strPtr(reply)),
	}, "\n") + "\n"
}

func TestANewTurnContinuesFromTheLastObservationOfTheSameRun(t *testing.T) {
	ctx := context.Background()
	path := "/tmp/rollout.jsonl"
	limits := scanTestLimits(4096, 1<<30, 4096, 4097)
	var noise strings.Builder
	for i := 0; i < 400; i++ {
		noise.WriteString(noiseLine(1000) + "\n")
	}
	first := turnRows("2026-10-25T01:00", "turn-a", "first prompt", "reply A") + noise.String()
	second := turnRows("2026-10-25T02:00", "turn-b", "second prompt", "reply B")
	sinceA, sinceB := "2026-10-25T01:00:00Z", "2026-10-25T02:00:00Z"
	read := func(s *Scanner, bot string, sent []string, sinceISO string) ReadOutcome {
		since, _ := rstime.ParseRFC3339(sinceISO)
		id := CacheIdentity{BotID: bot, RunID: "run", Since: sinceISO, Boundary: BoundaryKey{Purpose: ScanPurposeInFlightPrompt, PromptHash: PromptHash(sent)}}
		return s.ReadSuffixWith(ctx, path, id, limits, func(line string) bool { return IsTurnPromptCandidate(line, sent, since) })
	}
	for _, tc := range []struct {
		name        string
		firstScanAt string
		incremental bool
	}{
		{"observed before the new turn began", "2026-10-25T01:30:00Z", true},
		{"observed after the new turn began", "2026-10-25T02:30:00Z", false},
	} {
		mfs := newMemRolloutFS()
		clk := portstest.NewFakeClock(wallMS(t, tc.firstScanAt))
		scanner := NewScanner(mfs, clk)
		bot := fmt.Sprintf("incremental-%d", testIDSeq.Add(1))
		mfs.writeFile(path, []byte(first))
		if a := read(scanner, bot, []string{"first prompt"}, sinceA); !a.HasSuffix {
			t.Fatalf("%s: first turn: %+v", tc.name, a)
		}
		mfs.appendBytes(path, []byte(second))
		clk.Set(wallMS(t, "2026-10-25T02:45:00Z"))
		got := read(scanner, bot, []string{"second prompt"}, sinceB)
		fresh := read(NewScanner(mfs, portstest.NewFakeClock(1000)), bot, []string{"second prompt"}, sinceB)
		if !got.HasSuffix || got.Suffix != fresh.Suffix {
			t.Fatalf("%s: suffix differs from a fresh scan: %q vs %q", tc.name, got.Suffix, fresh.Suffix)
		}
		if reply, ok := CodexReplyForTurn(got.Suffix, []string{"second prompt"}, sinceB); !ok || reply != "reply B" {
			t.Fatalf("%s: reply %q %v", tc.name, reply, ok)
		}
		total := mfs.lenOf(path)
		if tc.incremental && got.BytesRead > total/4 {
			t.Fatalf("%s: read %d of %d bytes", tc.name, got.BytesRead, total)
		}
		if !tc.incremental && got.BytesRead < total {
			t.Fatalf("%s: must not reuse the earlier observation: read %d of %d", tc.name, got.BytesRead, total)
		}
	}
}

func TestAnInFlightScanOfARolloutPastTheCapReadsNothing(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	mfs.writeFile(path, []byte(strings.Repeat("x\n", 128)))
	scanner := NewScanner(mfs, portstest.NewFakeClock(1000))
	out := scanner.ReadSuffixWith(ctx, path, uniqueScanTestIdentity(), scanTestLimits(16, 64, 32, 33), func(string) bool { return false })
	if out.HasSuffix || out.Disposition != DispositionIncomplete || out.BytesRead != 0 {
		t.Fatalf("%+v", out)
	}
}

func TestAHooklessScanPastTheCapIsNotRepeatedEachPoll(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	limits := scanTestLimits(1024, 8192, 1024, 1025)
	sinceISO := "2026-10-25T00:59:00Z"
	since, _ := rstime.ParseRFC3339(sinceISO)
	id := CacheIdentity{BotID: fmt.Sprintf("overcap-%d", testIDSeq.Add(1)), RunID: "run", Since: sinceISO, Boundary: BoundaryKey{Purpose: ScanPurposeHooklessComplete}}
	scanner := NewScanner(mfs, portstest.NewFakeClock(1000))
	read := func() ReadOutcome {
		return scanner.ReadSuffixWith(ctx, path, id, limits, func(line string) bool { return IsTaskCompleteCandidate(line, since) })
	}
	var noise strings.Builder
	for i := 0; i < 40; i++ {
		noise.WriteString(noiseLine(500) + "\n")
	}
	mfs.writeFile(path, []byte(noise.String()))
	if out := read(); out.HasSuffix || out.Disposition != DispositionIncomplete || out.BytesRead != 8192 {
		t.Fatalf("first poll: %+v", out)
	}
	if out := read(); out.HasSuffix || out.Disposition != DispositionIncomplete || out.BytesRead != 0 {
		t.Fatalf("same file again: %+v", out)
	}
	mfs.appendBytes(path, []byte(noiseLine(500)+"\n"))
	if out := read(); out.HasSuffix || out.Disposition != DispositionIncomplete || out.BytesRead == 0 || out.BytesRead > 2048 {
		t.Fatalf("after a small append: %+v", out)
	}
	started := nativeEventLine("2026-10-25T01:00:00Z", "task_started", "turn", nil)
	mfs.appendBytes(path, []byte(started+"\n"+nativeEventLine("2026-10-25T01:00:05Z", "task_complete", "turn", strPtr("late reply"))+"\n"))
	out := read()
	if !out.HasSuffix || !strings.HasPrefix(out.Suffix, started) {
		t.Fatalf("a completion in the appended part is still found: %+v", out)
	}
	if reply, ok := CodexLatestReplySince(out.Suffix, sinceISO); !ok || reply != "late reply" {
		t.Fatalf("%q %v", reply, ok)
	}
}
