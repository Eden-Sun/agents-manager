package codexrollout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type testRolloutFS struct {
	*portstest.FakeLocalFS
}

func newMemRolloutFS() *testRolloutFS {
	f := portstest.NewFakeLocalFS(portstest.NewCallLog())
	f.Mkdir("/tmp")
	return &testRolloutFS{FakeLocalFS: f}
}

func (m *testRolloutFS) writeFile(path string, data []byte) {
	ctx := context.Background()
	if _, err := m.StatIdentity(ctx, path); err == nil {
		m.SetData(path, data)
		return
	}
	m.Seed(path, data, 0o600)
}

func (m *testRolloutFS) setMtime(path string, ft ports.FileTime) {
	ctx := context.Background()
	st, err := m.StatIdentity(ctx, path)
	if err != nil {
		panic(err)
	}
	m.SetIdentity(path, st.Instance, ft, st.Ctime)
}

func (m *testRolloutFS) overwriteAt(path string, offset int64, data []byte) {
	ctx := context.Background()
	raw, err := m.ReadFile(ctx, path, 0)
	if err != nil {
		panic(err)
	}
	end := int(offset) + len(data)
	if end > len(raw) {
		grown := make([]byte, end)
		copy(grown, raw)
		raw = grown
	}
	copy(raw[offset:], data)
	m.SetData(path, raw)
}

func (m *testRolloutFS) appendBytes(path string, data []byte) {
	ctx := context.Background()
	raw, err := m.ReadFile(ctx, path, 0)
	if err != nil {
		panic(err)
	}
	m.SetData(path, append(raw, data...))
}

func (m *testRolloutFS) truncate(path string, size int) {
	ctx := context.Background()
	raw, err := m.ReadFile(ctx, path, 0)
	if err != nil {
		panic(err)
	}
	if size < len(raw) {
		raw = raw[:size]
	}
	m.SetData(path, raw)
}

func (m *testRolloutFS) atomicReplace(path string, data []byte) uint64 {
	ctx := context.Background()
	if err := m.WriteFileAtomic(ctx, path, data, 0o600); err != nil {
		panic(err)
	}
	st, err := m.StatIdentity(ctx, path)
	if err != nil {
		panic(err)
	}
	return st.Instance.Ino
}

func (m *testRolloutFS) lenOf(path string) uint64 {
	st, err := m.StatIdentity(context.Background(), path)
	if err != nil {
		panic(err)
	}
	return uint64(st.Len)
}

func (m *testRolloutFS) readTail(path string, maxBytes uint64) string {
	raw, err := m.ReadFile(context.Background(), path, 0)
	if err != nil {
		panic(err)
	}
	start := 0
	if uint64(len(raw)) > maxBytes {
		start = len(raw) - int(maxBytes)
	}
	return lossyUTF8(raw[start:])
}

var testIDSeq atomic.Uint64

func scanTestLimits(chunk, maxScan uint64, maxLine int, overlap uint64) ScanLimits {
	return ScanLimits{
		ChunkBytes:        chunk,
		MaxScanBytes:      maxScan,
		MaxLineBytes:      maxLine,
		CacheOverlapBytes: overlap,
		CacheCap:          negativeCacheCap,
		CacheTTL:          negativeCacheTTL,
	}
}

func scanTestIdentity() CacheIdentity {
	var h [32]byte
	for i := range h {
		h[i] = 1
	}
	return CacheIdentity{
		BotID:    "bot",
		RunID:    "run",
		Since:    "2026-10-25T01:00:00Z",
		Boundary: BoundaryKey{Purpose: ScanPurposeInFlightPrompt, PromptHash: h},
	}
}

func uniqueScanTestIdentity() CacheIdentity {
	n := testIDSeq.Add(1)
	sent := []string{"cache invalidation prompt"}
	return CacheIdentity{
		BotID:    fmt.Sprintf("scanner-test-%d", n),
		RunID:    fmt.Sprintf("run-%d", n),
		Since:    "2026-10-25T00:59:00Z",
		Boundary: BoundaryKey{Purpose: ScanPurposeInFlightPrompt, PromptHash: PromptHash(sent)},
	}
}

func identityFor(sent []string, since string) CacheIdentity {
	n := testIDSeq.Add(1)
	return CacheIdentity{
		BotID:    fmt.Sprintf("scanner-test-%d", n),
		RunID:    fmt.Sprintf("run-%d", n),
		Since:    since,
		Boundary: BoundaryKey{Purpose: ScanPurposeInFlightPrompt, PromptHash: PromptHash(sent)},
	}
}

func cachedEntryState(cache *NegativeCache, identity CacheIdentity) (EntryState, bool) {
	return cache.EntryState(identity)
}

func cachedEntryCopy(cache *NegativeCache, identity CacheIdentity) (negativeEntry, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for _, e := range cache.entries {
		if e.Identity == identity {
			return e, true
		}
	}
	return negativeEntry{}, false
}

type interval struct {
	start, end uint64
}

func intervalUnionLen(intervals []interval) uint64 {
	sort.Slice(intervals, func(i, j int) bool {
		return intervals[i].start < intervals[j].start
	})
	var total uint64
	var has bool
	var cur interval
	for _, iv := range intervals {
		if !has {
			cur = iv
			has = true
			continue
		}
		if iv.start <= cur.end {
			if iv.end > cur.end {
				cur.end = iv.end
			}
		} else {
			total += cur.end - cur.start
			cur = iv
		}
	}
	if has {
		total += cur.end - cur.start
	}
	return total
}

func nativeEventLine(at, kind, id string, reply *string) string {
	payload := map[string]any{"type": kind, "turn_id": id}
	if reply != nil {
		payload["last_agent_message"] = *reply
	}
	s, err := serdejson.MarshalString(map[string]any{
		"type":      "event_msg",
		"timestamp": at,
		"payload":   payload,
	})
	if err != nil {
		panic(err)
	}
	return s
}

func noiseLine(outputLen int) string {
	base, _ := serdejson.MarshalString(map[string]any{
		"type":    "response_item",
		"payload": map[string]any{"type": "function_call_output", "output": ""},
	})
	rep := 0
	if outputLen > len(base) {
		rep = outputLen - len(base)
	}
	s, _ := serdejson.MarshalString(map[string]any{
		"type":    "response_item",
		"payload": map[string]any{"type": "function_call_output", "output": strings.Repeat("x", rep)},
	})
	return s
}

func cachedPromptLog(fileLen int) []byte {
	prompt := rolloutUserMsg("2026-10-25T01:00:00Z", "cache invalidation prompt")
	complete := rolloutTaskComplete("2026-10-25T01:00:05Z", "recovered synthetic reply")
	b := []byte(prompt + "\n" + complete + "\n")
	if len(b) > fileLen {
		panic("cachedPromptLog overflow")
	}
	for len(b) < fileLen {
		b = append(b, 'x')
	}
	return b
}

func readCachedPrompt(ctx context.Context, scanner *Scanner, path string, identity CacheIdentity, limits ScanLimits) ReadOutcome {
	since, _ := rstime.ParseRFC3339("2026-10-25T00:59:00Z")
	sent := []string{"cache invalidation prompt"}
	return scanner.ReadSuffixWith(ctx, path, identity, limits, func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
}

func recoveredCachedReply(suffix string) (string, bool) {
	return CodexReplyForTurn(suffix, []string{"cache invalidation prompt"}, "2026-10-25T00:59:00Z")
}

func scanFileDirect(
	ctx context.Context,
	mfs ports.LocalFS,
	path string,
	identity CacheIdentity,
	cache *NegativeCache,
	limits ScanLimits,
	now ports.MonoTime,
	candidate func(string) bool,
) (scanResult, uint64) {
	file, err := mfs.OpenRegular(ctx, path)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	reader := newCountingReader(file)
	before, err := currentSnapshot(ctx, mfs, path, file)
	if err != nil {
		panic(err)
	}
	plan := cache.plan(identity, before, now, limits)
	cacheHit := plan.Kind == planHit || plan.Kind == planPendingHit
	result, err := scanOpenFile(ctx, mfs, path, file, reader, before, plan, limits, candidate)
	if err != nil {
		panic(err)
	}
	if !cacheHit && result.stop == StopCompleteNoCandidate {
		beforeLen := uint64(before.Len)
		rs := readSetFromScan(&result, limits)
		allBytes, err := rs.bytes(0, beforeLen)
		if err != nil {
			panic(err)
		}
		var x uint64
		if idx := bytes.LastIndexByte(allBytes, '\n'); idx >= 0 {
			x = uint64(idx) + 1
		}
		prefixA, err := rs.anchor(x)
		if err != nil {
			panic(err)
		}
		eofA, err := rs.anchor(beforeLen)
		if err != nil {
			panic(err)
		}
		state := EntryNegativePartialEof
		if x == beforeLen {
			state = EntryNegativeNoCandidate
		}
		cache.storeObservation(
			identity,
			before,
			prefixProof{NoMatchEnd: x, Anchor: prefixA},
			observedEof{End: beforeLen, Anchor: eofA},
			state,
			candidateOffsets{},
			now,
			0,
			limits,
		)
	}
	return result, reader.bytesRead
}

func TestMacosLocalCodexRolloutExtractedPredicatesMatchOriginalInlineConditions(t *testing.T) {
	since, ok := rstime.ParseRFC3339("2026-10-25T01:00:00.500Z")
	if !ok {
		t.Fatal("parse since failed")
	}
	sent := []string{"known prompt"}
	tsSec, _ := since.Split()
	r7, _ := serdejson.MarshalString(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_complete", "completed_at": tsSec}})
	r8, _ := serdejson.MarshalString(map[string]any{"type": "event_msg", "timestamp": "bad", "payload": map[string]any{"type": "task_complete", "completed_at": tsSec + 1}})
	r9, _ := serdejson.MarshalString(map[string]any{"type": "event_msg", "timestamp": "bad", "payload": map[string]any{"type": "task_complete"}})
	rows := []string{
		rolloutUserMsg("2026-10-25T01:00:00.499Z", "known prompt"),
		rolloutUserMsg("2026-10-25T01:00:00.500Z", "known prompt"),
		rolloutUserMsg("2026-10-25T01:00:00.501Z", "known prompt"),
		rolloutUserMsg("2026-10-25T01:00:01Z", "different prompt"),
		rolloutTaskComplete("2026-10-25T01:00:00.499Z", "a"),
		rolloutTaskComplete("2026-10-25T01:00:00.500Z", "a"),
		rolloutTaskComplete("2026-10-25T01:00:00.501Z", "a"),
		r7,
		r8,
		r9,
		"not json",
	}
	for _, line := range rows {
		oldPrompt := func() bool {
			txt, ok := CodexUserText(line)
			if !ok || !slices.Contains(sent, txt) {
				return false
			}
			v, ok := decodeJSON(line)
			if !ok {
				return false
			}
			at, ok := jsonTimestamp(v)
			return ok && at.Compare(since) >= 0
		}()
		oldComplete := func() bool {
			v, ok := decodeJSON(line)
			if !ok {
				return false
			}
			if typ, ok := jsonString(v, "type"); !ok || typ != "event_msg" {
				return false
			}
			if pt, ok := jsonString(v, "payload", "type"); !ok || pt != "task_complete" {
				return false
			}
			if at, ok := jsonTimestamp(v); ok {
				return at.Compare(since) > 0
			}
			if at, ok := jsonInt64(v, "payload", "completed_at"); ok {
				return at > tsSec
			}
			return false
		}()
		if got := IsTurnPromptCandidate(line, sent, since); got != oldPrompt {
			t.Fatalf("prompt mismatch for %s: got %v want %v", line, got, oldPrompt)
		}
		if got := IsTaskCompleteCandidate(line, since); got != oldComplete {
			t.Fatalf("complete mismatch for %s: got %v want %v", line, got, oldComplete)
		}
	}
	if !IsTurnPromptCandidate(rows[1], sent, since) {
		t.Fatal("rows[1] should match prompt")
	}
	if IsTaskCompleteCandidate(rows[5], since) {
		t.Fatal("rows[5] should not match complete")
	}
	if !IsTaskCompleteCandidate(rows[8], since) {
		t.Fatal("rows[8] should match complete via completed_at")
	}
}

func TestMacosLocalCodexRolloutShortSuffixAndOldTailProduceIdenticalReplies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	since := "2026-10-25T00:59:00Z"
	sent := []string{"synthetic prompt"}
	logs := []string{
		rolloutUserMsg("2026-10-25T01:00:00Z", sent[0]) + "\n" + rolloutTaskComplete("2026-10-25T01:00:05Z", "answer") + "\n",
		nativeEventLine("2026-10-25T01:00:00Z", "task_started", "one", nil) + "\n" + rolloutUserMsg("2026-10-25T01:00:01Z", sent[0]) + "\n" + nativeEventLine("2026-10-25T01:00:05Z", "task_complete", "one", strPtr("native answer")) + "\n",
		rolloutUserMsg("2026-10-25T01:00:00Z", sent[0]) + "\n",
		rolloutUserMsg("2026-10-25T01:00:00Z", "other") + "\n" + rolloutTaskComplete("2026-10-25T01:00:05Z", "answer") + "\n",
		rolloutUserMsg("2026-10-25T00:58:00Z", "earlier prompt") + "\n" + rolloutTaskComplete("2026-10-25T00:58:05Z", "earlier answer") + "\n" + rolloutUserMsg("2026-10-25T01:00:00Z", sent[0]) + "\n" + rolloutTaskComplete("2026-10-25T01:00:05Z", "answer after earlier lines") + "\n",
	}
	chunk := int(CodexRolloutScanChunkBytes)
	for index, logStr := range logs {
		for _, size := range []int{len(logStr), chunk - 1, chunk, chunk + 1} {
			padding := size - len(logStr)
			contents := logStr
			if padding > 0 {
				if padding <= 256 {
					t.Fatalf("unexpected padding %d", padding)
				}
				contents = noiseLine(padding-1) + "\n" + logStr
			}
			if len(contents) != size {
				t.Fatalf("contents len %d != %d", len(contents), size)
			}
			mfs.writeFile(path, []byte(contents))
			old := mfs.readTail(path, CodexRolloutScanChunkBytes)
			tag := fmt.Sprintf("parity-%d-%d-%d", index, size, testIDSeq.Add(1))
			newSuf, newOK := scanner.ReadInFlightSuffix(ctx, path, tag, tag, sent, since)
			oldReply, oldOK := CodexReplyForTurn(old, sent, since)
			var newReply string
			var newReplyOK bool
			if newOK {
				newReply, newReplyOK = CodexReplyForTurn(newSuf, sent, since)
			}
			if index == 3 && size <= chunk {
				if old != contents || newOK || oldOK {
					t.Fatalf("case 3 short mismatch: newOK=%v oldOK=%v", newOK, oldOK)
				}
			}
			if index == 4 {
				if !newOK || len(newSuf) >= len(old) {
					t.Fatal("earlier lines must be trimmed")
				}
				if !strings.Contains(old, "earlier prompt") || strings.Contains(newSuf, "earlier prompt") {
					t.Fatal("earlier prompt must be excluded")
				}
				if !oldOK || oldReply != "answer after earlier lines" {
					t.Fatalf("oldReply = %q,%v", oldReply, oldOK)
				}
			}
			if newReplyOK != oldOK || newReply != oldReply {
				t.Fatalf("in-flight case %d size %d: new=(%q,%v) old=(%q,%v)", index, size, newReply, newReplyOK, oldReply, oldOK)
			}

			newSufH, newOKH := scanner.ReadHooklessSuffix(ctx, path, tag, tag, since)
			oldReplyH, oldOKH := CodexLatestReplySince(old, since)
			var newReplyH string
			var newReplyOKH bool
			if newOKH {
				newReplyH, newReplyOKH = CodexLatestReplySince(newSufH, since)
			}
			if newReplyOKH != oldOKH || newReplyH != oldReplyH {
				t.Fatalf("hookless case %d size %d: new=(%q,%v) old=(%q,%v)", index, size, newReplyH, newReplyOKH, oldReplyH, oldOKH)
			}
		}
	}
}

func TestMacosLocalCodexRolloutPromptMoreThanFourMibAwayCrossingBoundaryRecoversReply(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	since, _ := rstime.ParseRFC3339("2026-10-25T00:59:00Z")
	promptLine := rolloutUserMsg("2026-10-25T01:00:00Z", "synthetic prompt") + "\n"
	completeLine := rolloutTaskComplete("2026-10-25T01:00:05Z", "synthetic reply") + "\n"
	suffixLen := int(CodexRolloutScanChunkBytes) - len(promptLine)/2
	noiseLen := suffixLen - len(completeLine) - 1
	noise := noiseLine(noiseLen)
	if len(noise)+1+len(completeLine) != suffixLen {
		t.Fatalf("unexpected suffix math")
	}
	var buf bytes.Buffer
	buf.WriteString(promptLine)
	buf.WriteString(noise)
	buf.WriteByte('\n')
	buf.WriteString(completeLine)
	mfs.writeFile(path, buf.Bytes())

	sent := []string{"synthetic prompt"}
	cache := NewNegativeCache()
	clk := portstest.NewFakeClock(1000)
	res, bytesRead := scanFileDirect(ctx, mfs, path, scanTestIdentity(), cache, DefaultScanLimits(), clk.MonoNow(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if res.suffix == nil {
		t.Fatal("expected suffix crossing chunk boundary")
	}
	if got, ok := CodexReplyForTurn(*res.suffix, sent, "2026-10-25T00:59:00Z"); !ok || got != "synthetic reply" {
		t.Fatalf("got %q,%v", got, ok)
	}
	if res.candidateOffset == nil || bytesRead <= CodexRolloutScanChunkBytes || res.chunksRead != 2 {
		t.Fatalf("unexpected scan stats: off=%v bytesRead=%d chunks=%d", res.candidateOffset, bytesRead, res.chunksRead)
	}
}

func TestMacosLocalCodexRolloutCandidateInsideLastFourMibProvesPrefixOnce(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "synthetic prompt") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "synthetic reply") + "\n"
	prefix := noiseLine(int(CodexRolloutScanChunkBytes) + 128)
	mfs.writeFile(path, []byte(prefix+"\n"+logStr))
	fileLen := mfs.lenOf(path)
	if fileLen <= CodexRolloutScanChunkBytes {
		t.Fatal("expected file > 4 MiB")
	}

	since, _ := rstime.ParseRFC3339("2026-10-25T00:59:00Z")
	sent := []string{"synthetic prompt"}
	outcome := scanner.ReadSuffixWith(ctx, path, uniqueScanTestIdentity(), DefaultScanLimits(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if !outcome.HasSuffix {
		t.Fatal("expected suffix")
	}
	if got, ok := CodexReplyForTurn(outcome.Suffix, sent, "2026-10-25T00:59:00Z"); !ok || got != "synthetic reply" {
		t.Fatalf("got %q,%v", got, ok)
	}
	if outcome.ChunksRead != 2 || outcome.BytesRead != fileLen {
		t.Fatalf("chunks=%d bytes=%d want 2,%d", outcome.ChunksRead, outcome.BytesRead, fileLen)
	}
}

func TestMacosLocalCodexRolloutSamePromptBeforeSinceIsNotACandidate(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	logStr := rolloutUserMsg("2026-10-25T00:50:00Z", "synthetic prompt") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "synthetic reply") + "\n"
	mfs.writeFile(path, []byte(logStr))
	since, _ := rstime.ParseRFC3339("2026-10-25T01:00:00Z")
	sent := []string{"synthetic prompt"}
	cache := NewNegativeCache()
	clk := portstest.NewFakeClock(1000)
	res, _ := scanFileDirect(ctx, mfs, path, scanTestIdentity(), cache, scanTestLimits(32, 1024, 256, 257), clk.MonoNow(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if res.stop != StopCompleteNoCandidate || res.suffix != nil {
		t.Fatalf("stop=%s suffix=%v", res.stop, res.suffix)
	}
}

func TestMacosLocalCodexRolloutUserInputAfterTaskCompleteRejectsBothPaths(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	logStr := rolloutUserMsg("2026-10-25T01:00:00Z", "synthetic prompt") + "\n" +
		rolloutTaskComplete("2026-10-25T01:00:05Z", "synthetic reply") + "\n" +
		rolloutUserMsg("2026-10-25T01:00:06Z", "next input") + "\n"
	mfs.writeFile(path, []byte(logStr))
	since, _ := rstime.ParseRFC3339("2026-10-25T00:59:00Z")
	sent := []string{"synthetic prompt"}
	testLimits := scanTestLimits(1024, 4096, 2048, 2049)
	clk := portstest.NewFakeClock(1000)

	cache1 := NewNegativeCache()
	res1, _ := scanFileDirect(ctx, mfs, path, scanTestIdentity(), cache1, testLimits, clk.MonoNow(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if _, ok := CodexReplyForTurn(*res1.suffix, sent, "2026-10-25T00:59:00Z"); ok {
		t.Fatal("expected turn reply rejected")
	}

	cache2 := NewNegativeCache()
	res2, _ := scanFileDirect(ctx, mfs, path, scanTestIdentity(), cache2, testLimits, clk.MonoNow(), func(line string) bool {
		return IsTaskCompleteCandidate(line, since)
	})
	if _, ok := CodexLatestReplySince(*res2.suffix, "2026-10-25T00:59:00Z"); ok {
		t.Fatal("expected latest reply rejected")
	}
}

func TestMacosLocalCodexRolloutScanLimitFailsClosedWithoutNegativeCache(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	mfs.writeFile(path, bytes.Repeat([]byte("x\n"), 128))
	cache := NewNegativeCache()
	clk := portstest.NewFakeClock(1000)
	res, bytesRead := scanFileDirect(ctx, mfs, path, scanTestIdentity(), cache, scanTestLimits(16, 64, 32, 33), clk.MonoNow(), func(string) bool { return false })
	if res.stop != StopScanLimit || res.complete || bytesRead != 64 || cache.Len() != 0 {
		t.Fatalf("stop=%s complete=%v bytes=%d cacheLen=%d", res.stop, res.complete, bytesRead, cache.Len())
	}
}

func TestMacosLocalCodexRolloutOversizedLineFailsBeforeReadingTheWholeLine(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	path := "/tmp/rollout.jsonl"
	lineLen := 128
	mfs.writeFile(path, bytes.Repeat([]byte("xxxxxxxxxxxxxxxx"), lineLen/16))
	cache := NewNegativeCache()
	clk := portstest.NewFakeClock(1000)
	res, bytesRead := scanFileDirect(ctx, mfs, path, scanTestIdentity(), cache, scanTestLimits(16, 1024, 32, 33), clk.MonoNow(), func(string) bool { return false })
	if res.stop != StopLineTooLong || bytesRead >= uint64(lineLen) {
		t.Fatalf("stop=%s bytes=%d lineLen=%d", res.stop, bytesRead, lineLen)
	}
}

func TestMacosLocalCodexRolloutCompleteNegativeScanIsNotRepeatedAtSameFileLength(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	mfs.writeFile(path, []byte("noise\nnoise\nnoise\n"))
	id := uniqueScanTestIdentity()
	cfg := scanTestLimits(8, 1024, 32, 33)
	first := scanner.ReadSuffixWith(ctx, path, id, cfg, func(string) bool { return false })
	if first.HasSuffix || first.BytesRead != mfs.lenOf(path) {
		t.Fatalf("first=%+v", first)
	}
	second := scanner.ReadSuffixWith(ctx, path, id, cfg, func(string) bool { return false })
	if second.HasSuffix || second.ChunksRead != 0 || second.BytesRead != 0 {
		t.Fatalf("second=%+v", second)
	}
}

func TestMacosLocalCodexRolloutSameLengthInPlaceOverwriteInvalidatesCache(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	fileLen := 512
	mfs.writeFile(path, bytes.Repeat([]byte{'n'}, fileLen))
	mfs.setMtime(path, ports.FileTime{Sec: 1, Nsec: 0})

	id := uniqueScanTestIdentity()
	cfg := scanTestLimits(64, 4096, 1024, 1025)
	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.HasSuffix {
		t.Fatal("expected no suffix")
	}
	unchanged := readCachedPrompt(ctx, scanner, path, id, cfg)
	if unchanged.BytesRead != 0 {
		t.Fatalf("unchanged.BytesRead = %d", unchanged.BytesRead)
	}

	before, _ := mfs.StatIdentity(ctx, path)
	mfs.overwriteAt(path, 0, cachedPromptLog(fileLen))
	after, _ := mfs.StatIdentity(ctx, path)
	if before.Len != after.Len || !sameFileInstance(before.Instance, after.Instance) || before.Mtime == after.Mtime {
		t.Fatalf("metadata invariant violated")
	}

	rescanned := readCachedPrompt(ctx, scanner, path, id, cfg)
	if rescanned.BytesRead == 0 || !rescanned.HasSuffix {
		t.Fatalf("expected rescan with suffix, got %+v", rescanned)
	}
	if got, ok := recoveredCachedReply(rescanned.Suffix); !ok || got != "recovered synthetic reply" {
		t.Fatalf("got %q,%v", got, ok)
	}
}

func TestMacosLocalCodexRolloutSameLengthAtomicReplacementInvalidatesCache(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	fileLen := 512
	mfs.writeFile(path, bytes.Repeat([]byte{'n'}, fileLen))
	mfs.setMtime(path, ports.FileTime{Sec: 1, Nsec: 0})

	id := uniqueScanTestIdentity()
	cfg := scanTestLimits(64, 4096, 1024, 1025)
	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.HasSuffix {
		t.Fatal("expected no suffix")
	}
	unchanged := readCachedPrompt(ctx, scanner, path, id, cfg)
	if unchanged.BytesRead != 0 {
		t.Fatalf("unchanged.BytesRead = %d", unchanged.BytesRead)
	}

	oldSnap, _ := mfs.StatIdentity(ctx, path)
	newIno := mfs.atomicReplace(path, cachedPromptLog(fileLen))
	if oldSnap.Instance.Ino == newIno {
		t.Fatal("expected distinct inode")
	}

	rescanned := readCachedPrompt(ctx, scanner, path, id, cfg)
	if rescanned.BytesRead == 0 || !rescanned.HasSuffix {
		t.Fatalf("expected rescan with suffix")
	}
	if got, ok := recoveredCachedReply(rescanned.Suffix); !ok || got != "recovered synthetic reply" {
		t.Fatalf("got %q,%v", got, ok)
	}
}

type failAfterHandle struct {
	data      []byte
	failAfter uint64
	bytesRead uint64
}

func (r *failAfterHandle) ReadAt(_ context.Context, off int64, n int) ([]byte, error) {
	if r.bytesRead >= r.failAfter {
		return nil, errors.New("injected read failure")
	}
	allowed := min(n, int(r.failAfter-r.bytesRead))
	if off < 0 || int(off) >= len(r.data) {
		return nil, io.EOF
	}
	avail := len(r.data) - int(off)
	toRead := min(allowed, avail)
	out := append([]byte(nil), r.data[off:int(off)+toRead]...)
	r.bytesRead += uint64(len(out))
	if len(out) < n {
		return out, errors.New("injected read failure")
	}
	return out, nil
}

func (r *failAfterHandle) Stat(_ context.Context) (ports.FileStat, error) {
	return ports.FileStat{Len: int64(len(r.data))}, nil
}

func (r *failAfterHandle) Close() error { return nil }

func TestMacosLocalCodexRolloutPartialIOFailureFailsClosedWithActualBytes(t *testing.T) {
	failAfter := uint64(7)
	far := &failAfterHandle{data: bytes.Repeat([]byte{'n'}, 64), failAfter: failAfter}
	reader := newCountingReader(far)
	res, err := scanFromTail(context.Background(), reader, 64, 0, scanTestLimits(16, 64, 32, 33), func(string) bool { return false })
	var hasSuffix bool
	reportedBytes := reader.bytesRead
	if err == nil {
		hasSuffix = res.suffix != nil
		reportedBytes = res.bytesScanned
	}
	if reader.bytesRead != failAfter || reportedBytes != failAfter || hasSuffix {
		t.Fatalf("reader=%d reported=%d hasSuffix=%v err=%v", reader.bytesRead, reportedBytes, hasSuffix, err)
	}
}

func TestMacosLocalCodexRolloutIncreasedFileLengthReadsAppendAndOverlap(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	mfs.writeFile(path, bytes.Repeat([]byte("noise\n"), 64))
	id := uniqueScanTestIdentity()
	cfg := scanTestLimits(64, 4096, 32, 33)
	first := scanner.ReadSuffixWith(ctx, path, id, cfg, func(string) bool { return false })
	if first.HasSuffix {
		t.Fatal("expected no suffix")
	}
	oldLen := mfs.lenOf(path)
	appended := []byte("new-noise\n")
	mfs.appendBytes(path, appended)
	second := scanner.ReadSuffixWith(ctx, path, id, cfg, func(string) bool { return false })
	if second.HasSuffix || second.BytesRead != mfs.lenOf(path) || second.BytesRead != oldLen+uint64(len(appended)) {
		t.Fatalf("second=%+v oldLen=%d", second, oldLen)
	}
}

func TestMacosLocalCodexRolloutPartialUserRowKeepsXAtSealedLineAndEntersPending(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	id := uniqueScanTestIdentity()
	completeRow := rolloutUserMsg("2026-10-25T01:00:00Z", "cache invalidation prompt")
	partial := completeRow[:len(completeRow)-1]
	initial := append([]byte("noise\n"), []byte(partial)...)
	mfs.writeFile(path, initial)
	cfg := scanTestLimits(4096, 1<<20, 4096, codexRolloutCacheOverlapByte)

	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.Disposition != DispositionNoCandidate || first.BytesRead != uint64(len(initial)) {
		t.Fatalf("first=%+v", first)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryNegativePartialEof {
		t.Fatalf("state=%s,%v", st, ok)
	}
	before, ok := cachedEntryCopy(scanner.Cache, id)
	if !ok || before.Prefix.NoMatchEnd != uint64(len("noise\n")) {
		t.Fatalf("before=%+v,%v", before, ok)
	}

	mfs.appendBytes(path, []byte("}\n"))
	newLen := mfs.lenOf(path)
	second := readCachedPrompt(ctx, scanner, path, id, cfg)
	if second.Disposition != DispositionPendingCandidate || second.HasSuffix || second.BytesRead != newLen {
		t.Fatalf("second=%+v newLen=%d", second, newLen)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryPendingWaitingCompletion {
		t.Fatalf("state=%s,%v", st, ok)
	}
	pending, _ := cachedEntryCopy(scanner.Cache, id)
	if pending.Prefix.NoMatchEnd != uint64(len("noise\n")) || pending.Candidate.FirstSeenMatch == nil || *pending.Candidate.FirstSeenMatch != uint64(len("noise\n")) {
		t.Fatalf("pending=%+v", pending)
	}

	unchanged := readCachedPrompt(ctx, scanner, path, id, cfg)
	if unchanged.BytesRead != 0 {
		t.Fatalf("unchanged.BytesRead=%d", unchanged.BytesRead)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryPendingWaitingCompletion {
		t.Fatalf("state=%s,%v", st, ok)
	}
}

func TestMacosLocalCodexRolloutSealedProofOffsetsCountRawBytes(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	id := uniqueScanTestIdentity()
	raw := []byte("\xffnoise\n")
	mfs.writeFile(path, raw)

	outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(string) bool { return false })
	if outcome.Disposition != DispositionNoCandidate {
		t.Fatalf("disposition=%s", outcome.Disposition)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryNegativeNoCandidate {
		t.Fatalf("state=%s,%v", st, ok)
	}
	entry, _ := cachedEntryCopy(scanner.Cache, id)
	if entry.Prefix.NoMatchEnd != uint64(len(raw)) {
		t.Fatalf("no_match_end=%d want %d", entry.Prefix.NoMatchEnd, len(raw))
	}
}

func TestMacosLocalCodexRolloutPendingSecondAndThirdPollsReadOnlyDeltaOverlapAndPrefixAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	id := uniqueScanTestIdentity()
	noise := noiseLine(256)
	prompt := rolloutUserMsg("2026-10-25T01:00:00Z", "cache invalidation prompt")
	var buf bytes.Buffer
	for range 4096 {
		buf.WriteString(noise)
		buf.WriteByte('\n')
	}
	buf.WriteString(prompt)
	buf.WriteByte('\n')
	for range 36864 {
		buf.WriteString(noise)
		buf.WriteByte('\n')
	}
	mfs.writeFile(path, buf.Bytes())
	cfg := scanTestLimits(4*1024*1024, 32*1024*1024, 4096, codexRolloutCacheOverlapByte)

	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.Disposition != DispositionPendingCandidate || first.BytesRead != mfs.lenOf(path) {
		t.Fatalf("first=%+v", first)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryPendingWaitingCompletion {
		t.Fatalf("state=%s,%v", st, ok)
	}
	firstEntry, _ := cachedEntryCopy(scanner.Cache, id)
	if firstEntry.Prefix.NoMatchEnd <= prefixAnchorBytes || firstEntry.Prefix.Anchor.End >= firstEntry.Observed.End-cfg.CacheOverlapBytes {
		t.Fatalf("anchor placement unexpected: %+v", firstEntry)
	}

	for _, app := range [][]byte{[]byte("second-poll\n"), []byte("third-poll\n")} {
		oldEOF := mfs.lenOf(path)
		mfs.appendBytes(path, app)
		outcome := readCachedPrompt(ctx, scanner, path, id, cfg)
		wantBytes := cfg.CacheOverlapBytes + uint64(len(app)) + prefixAnchorBytes
		if outcome.Disposition != DispositionPendingCandidate || outcome.HasSuffix || outcome.BytesRead != wantBytes {
			t.Fatalf("outcome=%+v wantBytes=%d", outcome, wantBytes)
		}
		updated, _ := cachedEntryCopy(scanner.Cache, id)
		if updated.Observed.End != oldEOF+uint64(len(app)) {
			t.Fatalf("observed.End=%d want %d", updated.Observed.End, oldEOF+uint64(len(app)))
		}
	}
}

func TestMacosLocalCodexRolloutPendingCompletionAppendReadsExactIntervalUnion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	id := uniqueScanTestIdentity()
	noise := noiseLine(256)
	start := nativeEventLine("2026-10-25T00:59:59Z", "task_started", "turn-pending", nil)
	prompt := rolloutUserMsg("2026-10-25T01:00:00Z", "cache invalidation prompt")
	var buf bytes.Buffer
	for range 4096 {
		buf.WriteString(noise)
		buf.WriteByte('\n')
	}
	buf.WriteString(start)
	buf.WriteByte('\n')
	buf.WriteString(prompt)
	buf.WriteByte('\n')
	for range 36864 {
		buf.WriteString(noise)
		buf.WriteByte('\n')
	}
	mfs.writeFile(path, buf.Bytes())
	cfg := scanTestLimits(4*1024*1024, 32*1024*1024, 4096, codexRolloutCacheOverlapByte)

	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.Disposition != DispositionPendingCandidate {
		t.Fatalf("first=%+v", first)
	}
	previous, _ := cachedEntryCopy(scanner.Cache, id)
	suffixStart := *previous.Candidate.SuffixStart
	deltaStart := saturatingSub(previous.Observed.End, cfg.CacheOverlapBytes)
	if suffixStart >= deltaStart {
		t.Fatalf("expected suffixStart < deltaStart")
	}

	complete := nativeEventLine("2026-10-25T01:00:05Z", "task_complete", "turn-pending", strPtr("append completion reply"))
	mfs.appendBytes(path, []byte(complete+"\n"))
	newLen := mfs.lenOf(path)

	completed := readCachedPrompt(ctx, scanner, path, id, cfg)
	if completed.Disposition != DispositionCandidateReady {
		t.Fatalf("completed=%+v", completed)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryReadyCandidate {
		t.Fatalf("state=%s,%v", st, ok)
	}
	if got, ok := CodexReplyForTurn(completed.Suffix, []string{"cache invalidation prompt"}, "2026-10-25T00:59:00Z"); !ok || got != "append completion reply" {
		t.Fatalf("got %q,%v", got, ok)
	}

	expectedUnion := intervalUnionLen([]interval{
		{deltaStart, newLen},
		{previous.Prefix.Anchor.Start, previous.Prefix.Anchor.End},
		{previous.Observed.Anchor.Start, previous.Observed.Anchor.End},
		{suffixStart, newLen},
	})
	if completed.BytesRead != expectedUnion || completed.BytesRead > cfg.MaxScanBytes {
		t.Fatalf("bytesRead=%d expectedUnion=%d max=%d", completed.BytesRead, expectedUnion, cfg.MaxScanBytes)
	}
}

func TestMacosLocalCodexRolloutAnchorMismatchRescanUsesSameBudgetAndDropsEntry(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	id := uniqueScanTestIdentity()
	prompt := rolloutUserMsg("2026-10-25T01:00:00Z", "cache invalidation prompt")
	var initial bytes.Buffer
	initial.Write(bytes.Repeat([]byte("noise\n"), 2000))
	initial.WriteString(prompt)
	initial.WriteByte('\n')
	initial.Write(bytes.Repeat([]byte("tail\n"), 1000))
	mfs.writeFile(path, initial.Bytes())
	cfg := scanTestLimits(4096, uint64(initial.Len()), 1024, 8193)

	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.Disposition != DispositionPendingCandidate || first.BytesRead != uint64(initial.Len()) {
		t.Fatalf("first=%+v", first)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryPendingWaitingCompletion {
		t.Fatalf("state=%s,%v", st, ok)
	}

	oldLen := uint64(initial.Len())
	mfs.overwriteAt(path, int64(oldLen-1), []byte("x"))
	mfs.appendBytes(path, []byte("\nnoise\n"))

	failed := readCachedPrompt(ctx, scanner, path, id, cfg)
	if failed.HasSuffix || failed.Disposition != DispositionIncomplete || failed.BytesRead > cfg.MaxScanBytes {
		t.Fatalf("failed=%+v", failed)
	}
	if _, ok := cachedEntryState(scanner.Cache, id); ok {
		t.Fatal("expected no cache entry after rescan budget failure")
	}
}

func TestMacosLocalCodexRolloutReadySameEOFRebuildsSuffixForParserRetry(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	id := uniqueScanTestIdentity()
	since, _ := rstime.ParseRFC3339("2026-10-25T00:59:00Z")
	sent := []string{"cache invalidation prompt"}
	start := nativeEventLine("2026-10-25T01:00:00.000Z", "task_started", "turn-a", nil)
	prompt := rolloutUserMsg("2026-10-25T01:00:00.100Z", sent[0])
	complete := nativeEventLine("2026-10-25T01:00:00.200Z", "task_complete", "turn-a", strPtr("retry reply"))
	prefix := "prefix-noise\n"
	logStr := prefix + start + "\n" + prompt + "\n" + complete + "\n"
	mfs.writeFile(path, []byte(logStr))
	cfg := scanTestLimits(4096, 1<<20, 4096, codexRolloutCacheOverlapByte)
	readFn := func() ReadOutcome {
		return scanner.ReadSuffixWith(ctx, path, id, cfg, func(line string) bool {
			return IsTurnPromptCandidate(line, sent, since)
		})
	}

	first := readFn()
	if !first.HasSuffix {
		t.Fatal("expected suffix")
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryReadyCandidate {
		t.Fatalf("state=%s,%v", st, ok)
	}
	if got, ok := CodexReplyForTurn(first.Suffix, sent, "2026-10-25T00:59:00Z"); !ok || got != "retry reply" {
		t.Fatalf("got %q,%v", got, ok)
	}

	second := readFn()
	if !second.HasSuffix || second.Suffix != first.Suffix || second.BytesRead != uint64(len(logStr)-len(prefix)) {
		t.Fatalf("second=%+v", second)
	}
	if got, ok := CodexReplyForTurn(second.Suffix, sent, "2026-10-25T00:59:00Z"); !ok || got != "retry reply" {
		t.Fatalf("got %q,%v", got, ok)
	}
}

func TestMacosLocalCodexRolloutNativeDuplicatePromptSinceARejectsSinceBReturnsB(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	sent := []string{"same native prompt"}
	rows := []string{
		nativeEventLine("2026-10-25T01:00:00.000Z", "task_started", "turn-a", nil),
		rolloutUserMsg("2026-10-25T01:00:00.100Z", sent[0]),
		nativeEventLine("2026-10-25T01:00:00.200Z", "task_complete", "turn-a", strPtr("reply A")),
		nativeEventLine("2026-10-25T01:00:00.300Z", "task_started", "turn-b", nil),
		rolloutUserMsg("2026-10-25T01:00:00.400Z", sent[0]),
		nativeEventLine("2026-10-25T01:00:00.500Z", "task_complete", "turn-b", strPtr("reply B")),
	}
	mfs.writeFile(path, []byte(strings.Join(rows, "\n")+"\n"))

	cases := []struct {
		sinceISO string
		want     string
		wantOK   bool
	}{
		{"2026-10-25T01:00:00.050Z", "", false},
		{"2026-10-25T01:00:00.300Z", "reply B", true},
	}
	for _, tc := range cases {
		id := identityFor(sent, tc.sinceISO)
		since, _ := rstime.ParseRFC3339(tc.sinceISO)
		outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(line string) bool {
			return IsTurnPromptCandidate(line, sent, since)
		})
		if !outcome.HasSuffix {
			t.Fatalf("expected suffix for %s", tc.sinceISO)
		}
		got, ok := CodexReplyForTurn(outcome.Suffix, sent, tc.sinceISO)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("since=%s got=(%q,%v) want=(%q,%v)", tc.sinceISO, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestMacosLocalCodexRolloutLatestNativeStartPreservesEarlierPromptForParserRejection(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	sent := []string{"same native prompt"}
	sinceISO := "2026-10-25T01:00:00.050Z"
	taskCompleteWithoutID, _ := serdejson.MarshalString(map[string]any{
		"type":      "event_msg",
		"timestamp": "2026-10-25T01:00:00.500Z",
		"payload":   map[string]any{"type": "task_complete", "last_agent_message": "must be rejected"},
	})
	rows := []string{
		rolloutUserMsg("2026-10-25T01:00:00.100Z", sent[0]),
		nativeEventLine("2026-10-25T01:00:00.300Z", "task_started", "turn-b", nil),
		rolloutUserMsg("2026-10-25T01:00:00.400Z", sent[0]),
		taskCompleteWithoutID,
	}
	mfs.writeFile(path, []byte(strings.Join(rows, "\n")+"\n"))
	id := identityFor(sent, sinceISO)
	since, _ := rstime.ParseRFC3339(sinceISO)
	outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if !outcome.HasSuffix || !strings.HasPrefix(outcome.Suffix, rows[0]) || !strings.Contains(outcome.Suffix, rows[1]) {
		t.Fatalf("unexpected suffix: %+v", outcome)
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryReadyCandidate {
		t.Fatalf("state=%s,%v", st, ok)
	}
	if _, ok := CodexReplyForTurn(outcome.Suffix, sent, sinceISO); ok {
		t.Fatal("expected rejection")
	}
}

func TestMacosLocalCodexRolloutNativeAbortBackwardsClockAndMillisecondWindowReachParser(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	sent := []string{"integration prompt"}
	cases := []struct {
		rows   []string
		since  string
		want   string
		wantOK bool
	}{
		{
			rows: []string{
				nativeEventLine("2026-10-25T01:00:00.100Z", "task_started", "turn-a", nil),
				rolloutUserMsg("2026-10-25T01:00:00.200Z", sent[0]),
				nativeEventLine("2026-10-25T01:00:00.300Z", "task_aborted", "turn-a", nil),
				nativeEventLine("2026-10-25T01:00:00.400Z", "task_complete", "turn-a", strPtr("aborted reply")),
			},
			since: "2026-10-25T01:00:00.000Z",
		},
		{
			rows: []string{
				nativeEventLine("2026-10-25T01:00:00.300Z", "task_started", "turn-a", nil),
				rolloutUserMsg("2026-10-25T01:00:00.200Z", sent[0]),
				nativeEventLine("2026-10-25T01:00:00.400Z", "task_complete", "turn-a", strPtr("backwards reply")),
			},
			since: "2026-10-25T01:00:00.000Z",
		},
		{
			rows: []string{
				nativeEventLine("2026-10-25T01:00:00.010Z", "task_started", "turn-a", nil),
				rolloutUserMsg("2026-10-25T01:00:00.020Z", sent[0]),
				nativeEventLine("2026-10-25T01:00:00.030Z", "task_complete", "turn-a", strPtr("reply A")),
				nativeEventLine("2026-10-25T01:00:00.040Z", "task_started", "turn-b", nil),
				rolloutUserMsg("2026-10-25T01:00:00.050Z", sent[0]),
				nativeEventLine("2026-10-25T01:00:00.060Z", "task_complete", "turn-b", strPtr("millisecond reply B")),
			},
			since:  "2026-10-25T01:00:00.035Z",
			want:   "millisecond reply B",
			wantOK: true,
		},
	}
	for _, tc := range cases {
		mfs.writeFile(path, []byte(strings.Join(tc.rows, "\n")+"\n"))
		id := identityFor(sent, tc.since)
		sinceAt, _ := rstime.ParseRFC3339(tc.since)
		outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(line string) bool {
			return IsTurnPromptCandidate(line, sent, sinceAt)
		})
		if !outcome.HasSuffix {
			t.Fatalf("expected suffix for since=%s", tc.since)
		}
		got, ok := CodexReplyForTurn(outcome.Suffix, sent, tc.since)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("got=(%q,%v) want=(%q,%v)", got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestMacosLocalCodexRolloutHooklessSuffixStartsAtNearestNativeTask(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	sinceISO := "2026-10-25T00:59:00Z"
	n := testIDSeq.Add(1)
	id := CacheIdentity{
		BotID:    fmt.Sprintf("scanner-hookless-%d", n),
		RunID:    fmt.Sprintf("run-%d", n),
		Since:    sinceISO,
		Boundary: BoundaryKey{Purpose: ScanPurposeHooklessComplete},
	}
	oldStart := nativeEventLine("2026-10-25T00:58:00Z", "task_started", "old", nil)
	currentStart := nativeEventLine("2026-10-25T01:00:00Z", "task_started", "current", nil)
	complete := nativeEventLine("2026-10-25T01:00:05Z", "task_complete", "current", strPtr("hookless reply"))
	mfs.writeFile(path, []byte(oldStart+"\n"+currentStart+"\n"+complete+"\n"))
	since, _ := rstime.ParseRFC3339(sinceISO)
	outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(line string) bool {
		return IsTaskCompleteCandidate(line, since)
	})
	if !outcome.HasSuffix || !strings.HasPrefix(outcome.Suffix, currentStart) || strings.Contains(outcome.Suffix, oldStart) {
		t.Fatalf("unexpected suffix: %+v", outcome)
	}
	if got, ok := CodexLatestReplySince(outcome.Suffix, sinceISO); !ok || got != "hookless reply" {
		t.Fatalf("got %q,%v", got, ok)
	}
}

func TestMacosLocalCodexRolloutIDContradictionKeepsSuffixForExistingParserToReject(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	sent := []string{"contradiction prompt"}
	sinceISO := "2026-10-25T00:59:00Z"
	rows := []string{
		nativeEventLine("2026-10-25T01:00:00Z", "task_started", "turn-a", nil),
		rolloutUserMsg("2026-10-25T01:00:01Z", sent[0]),
		nativeEventLine("2026-10-25T01:00:02Z", "task_complete", "turn-b", strPtr("wrong reply")),
	}
	mfs.writeFile(path, []byte(strings.Join(rows, "\n")+"\n"))
	id := identityFor(sent, sinceISO)
	since, _ := rstime.ParseRFC3339(sinceISO)
	outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if !outcome.HasSuffix {
		t.Fatal("expected suffix")
	}
	if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryReadyCandidate {
		t.Fatalf("state=%s,%v", st, ok)
	}
	if _, ok := CodexReplyForTurn(outcome.Suffix, sent, sinceISO); ok {
		t.Fatal("expected parser rejection")
	}
}

func TestMacosLocalCodexRolloutNativeWindowWithoutStartedRowFailsClosedWithoutCache(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	sent := []string{"missing start prompt"}
	sinceISO := "2026-10-25T00:59:00Z"
	rows := []string{
		rolloutUserMsg("2026-10-25T01:00:01Z", sent[0]),
		nativeEventLine("2026-10-25T01:00:02Z", "task_complete", "turn-a", strPtr("incomplete window")),
	}
	mfs.writeFile(path, []byte(strings.Join(rows, "\n")+"\n"))
	id := identityFor(sent, sinceISO)
	since, _ := rstime.ParseRFC3339(sinceISO)
	outcome := scanner.ReadSuffixWith(ctx, path, id, DefaultScanLimits(), func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	if outcome.HasSuffix || outcome.Disposition != DispositionIncomplete {
		t.Fatalf("outcome=%+v", outcome)
	}
	if _, ok := cachedEntryState(scanner.Cache, id); ok {
		t.Fatal("expected no cache entry")
	}
}

func TestMacosLocalCodexRolloutEachEntryStateHandlesEachMutationWithExactReads(t *testing.T) {
	type mutation int
	const (
		mutAppend mutation = iota
		mutSameLengthVersion
		mutTruncate
		mutReplace
		mutAnchorMismatch
	)
	states := []EntryState{
		EntryNegativeNoCandidate,
		EntryNegativePartialEof,
		EntryPendingWaitingCompletion,
		EntryReadyCandidate,
	}
	mutations := []mutation{
		mutAppend,
		mutSameLengthVersion,
		mutTruncate,
		mutReplace,
		mutAnchorMismatch,
	}
	cfg := scanTestLimits(4096, 1<<20, 1024, 8193)
	prefix := bytes.Repeat([]byte("noise\n"), 5000)
	sent := []string{"cache invalidation prompt"}
	ctx := context.Background()

	for _, state := range states {
		for _, mut := range mutations {
			mfs := newMemRolloutFS()
			clk := portstest.NewFakeClock(1000)
			scanner := NewScanner(mfs, clk)
			path := "/tmp/rollout.jsonl"
			id := uniqueScanTestIdentity()
			var initial bytes.Buffer
			initial.Write(prefix)
			switch state {
			case EntryNegativeNoCandidate:
				initial.WriteString("noise\n")
			case EntryNegativePartialEof:
				initial.WriteString("unfinished")
			case EntryPendingWaitingCompletion:
				initial.WriteString(rolloutUserMsg("2026-10-25T01:00:00Z", sent[0]))
				initial.WriteByte('\n')
				initial.WriteString("tail\n")
			case EntryReadyCandidate:
				initial.WriteString(rolloutUserMsg("2026-10-25T01:00:00Z", sent[0]))
				initial.WriteByte('\n')
				initial.WriteString(rolloutTaskComplete("2026-10-25T01:00:05Z", "matrix reply"))
				initial.WriteByte('\n')
				initial.WriteString("tail\n")
			case EntryIncompleteOverCap:
				t.Fatalf("%s is not part of this matrix", state)
			}
			mfs.writeFile(path, initial.Bytes())
			setup := readCachedPrompt(ctx, scanner, path, id, cfg)
			if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != state {
				t.Fatalf("setup state=%s,%v want %s", st, ok, state)
			}
			if setup.HasSuffix != (state == EntryReadyCandidate) {
				t.Fatalf("setup suffix mismatch for %s", state)
			}
			oldLen := uint64(initial.Len())

			var expectedState EntryState
			switch mut {
			case mutAppend:
				mfs.appendBytes(path, []byte("noise\n"))
				switch state {
				case EntryNegativeNoCandidate, EntryNegativePartialEof:
					expectedState = EntryNegativeNoCandidate
				case EntryPendingWaitingCompletion:
					expectedState = EntryPendingWaitingCompletion
				case EntryReadyCandidate:
					expectedState = EntryReadyCandidate
				case EntryIncompleteOverCap:
					t.Fatalf("%s is not part of this matrix", state)
				}
			case mutSameLengthVersion:
				mfs.overwriteAt(path, 0, []byte("X"))
				mfs.setMtime(path, ports.FileTime{Sec: 1, Nsec: 0})
				expectedState = state
			case mutTruncate:
				mfs.truncate(path, len(prefix))
				expectedState = EntryNegativeNoCandidate
			case mutReplace:
				mfs.atomicReplace(path, []byte("replacement\n"))
				expectedState = EntryNegativeNoCandidate
			case mutAnchorMismatch:
				mfs.overwriteAt(path, int64(oldLen-1), []byte("x"))
				mfs.appendBytes(path, []byte("\nnoise\n"))
				switch state {
				case EntryNegativeNoCandidate, EntryNegativePartialEof:
					expectedState = EntryNegativeNoCandidate
				case EntryPendingWaitingCompletion:
					expectedState = EntryPendingWaitingCompletion
				case EntryReadyCandidate:
					expectedState = EntryReadyCandidate
				case EntryIncompleteOverCap:
					t.Fatalf("%s is not part of this matrix", state)
				}
			}

			afterLen := mfs.lenOf(path)
			outcome := readCachedPrompt(ctx, scanner, path, id, cfg)
			if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != expectedState {
				t.Fatalf("state/mutation %s/%d: got %s,%v want %s", state, mut, st, ok, expectedState)
			}
			if outcome.HasSuffix != (expectedState == EntryReadyCandidate) {
				t.Fatalf("state/mutation %s/%d: HasSuffix=%v", state, mut, outcome.HasSuffix)
			}
			expectedBytes := afterLen
			if mut == mutAppend {
				expectedBytes = afterLen - oldLen + cfg.CacheOverlapBytes
			}
			if outcome.BytesRead != expectedBytes {
				t.Fatalf("state/mutation %s/%d: BytesRead=%d want %d", state, mut, outcome.BytesRead, expectedBytes)
			}
			scanner.Cache.forget(id)
		}
	}
}

type shortEOFHandle struct {
	data []byte
}

func (h *shortEOFHandle) ReadAt(_ context.Context, offset int64, n int) ([]byte, error) {
	if offset < 0 || int(offset) >= len(h.data) {
		return nil, nil
	}
	end := min(int(offset)+n, len(h.data))
	return append([]byte(nil), h.data[offset:end]...), nil
}

func (h *shortEOFHandle) Stat(_ context.Context) (ports.FileStat, error) {
	return ports.FileStat{Len: int64(len(h.data))}, nil
}

func (h *shortEOFHandle) Close() error { return nil }

func TestReadExactAtRejectsShortReadAtEOF(t *testing.T) {
	ctx := context.Background()
	h := &shortEOFHandle{data: []byte("abc")}
	reader := newCountingReader(h)
	_, err := reader.readExactAt(ctx, 0, 10)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err=%v want %v", err, io.ErrUnexpectedEOF)
	}
	if reader.bytesRead != 3 {
		t.Fatalf("bytesRead=%d want 3", reader.bytesRead)
	}

	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(mfs, clk)
	path := "/tmp/rollout.jsonl"
	mfs.writeFile(path, bytes.Repeat([]byte("n"), 128))
	id := uniqueScanTestIdentity()
	cfg := scanTestLimits(64, 4096, 1024, 1025)
	var once sync.Once
	mfs.AfterRead(path, func() {
		once.Do(func() {
			mfs.truncate(path, 32)
		})
	})
	outcome := readCachedPrompt(ctx, scanner, path, id, cfg)
	if outcome.HasSuffix || outcome.Disposition != DispositionIncomplete {
		t.Fatalf("outcome=%+v want incomplete", outcome)
	}
	if scanner.Cache.Len() != 0 {
		t.Fatalf("cache len=%d want 0", scanner.Cache.Len())
	}
}

type unknownInstanceHandle struct {
	ports.FileHandle
}

func (h unknownInstanceHandle) Stat(ctx context.Context) (ports.FileStat, error) {
	st, err := h.FileHandle.Stat(ctx)
	st.Instance = ports.FileInstance{}
	return st, err
}

type unknownInstanceFS struct {
	ports.LocalFS
}

func (f unknownInstanceFS) OpenRegular(ctx context.Context, path string) (ports.FileHandle, error) {
	h, err := f.LocalFS.OpenRegular(ctx, path)
	if err != nil {
		return nil, err
	}
	return unknownInstanceHandle{FileHandle: h}, nil
}

func (f unknownInstanceFS) StatIdentity(ctx context.Context, path string) (ports.FileStat, error) {
	st, err := f.LocalFS.StatIdentity(ctx, path)
	st.Instance = ports.FileInstance{}
	return st, err
}

func TestUnknownFileInstanceNeverCaches(t *testing.T) {
	ctx := context.Background()
	mfs := newMemRolloutFS()
	clk := portstest.NewFakeClock(1000)
	scanner := NewScanner(unknownInstanceFS{LocalFS: mfs}, clk)
	path := "/tmp/rollout.jsonl"
	noise := bytes.Repeat([]byte("noise\n"), 20)
	mfs.writeFile(path, noise)

	id := uniqueScanTestIdentity()
	cfg := scanTestLimits(64, 4096, 1024, 1025)
	first := readCachedPrompt(ctx, scanner, path, id, cfg)
	if first.HasSuffix || first.Disposition != DispositionNoCandidate {
		t.Fatalf("first=%+v", first)
	}
	if scanner.Cache.Len() != 0 {
		t.Fatalf("cache len=%d want 0 when Known=false", scanner.Cache.Len())
	}
	second := readCachedPrompt(ctx, scanner, path, id, cfg)
	if second.BytesRead != uint64(len(noise)) {
		t.Fatalf("second.BytesRead=%d want %d (must not hit cache)", second.BytesRead, len(noise))
	}
	if scanner.Cache.Len() != 0 {
		t.Fatalf("cache len=%d want 0", scanner.Cache.Len())
	}

	readyData := cachedPromptLog(512)
	mfs.SetData(path, readyData)
	firstReady := readCachedPrompt(ctx, scanner, path, id, cfg)
	if !firstReady.HasSuffix || firstReady.Disposition != DispositionCandidateReady {
		t.Fatalf("firstReady=%+v", firstReady)
	}
	if scanner.Cache.Len() != 0 {
		t.Fatalf("cache len=%d want 0 when Known=false", scanner.Cache.Len())
	}
	secondReady := readCachedPrompt(ctx, scanner, path, id, cfg)
	if !secondReady.HasSuffix || secondReady.BytesRead == 0 {
		t.Fatalf("secondReady=%+v want full rescan without cache", secondReady)
	}
}

func TestScanRejectsFileReplacedMidScanViaWriteFileAtomicAndRename(t *testing.T) {
	ctx := context.Background()
	fileLen := 512
	cfg := scanTestLimits(64, 4096, 1024, 1025)

	t.Run("write_file_atomic", func(t *testing.T) {
		mfs := newMemRolloutFS()
		clk := portstest.NewFakeClock(1000)
		scanner := NewScanner(mfs, clk)
		path := "/tmp/rollout.jsonl"
		mfs.writeFile(path, bytes.Repeat([]byte("n"), fileLen))
		id := uniqueScanTestIdentity()

		var once sync.Once
		mfs.AfterRead(path, func() {
			once.Do(func() {
				if err := mfs.WriteFileAtomic(ctx, path, cachedPromptLog(fileLen), 0o600); err != nil {
					panic(err)
				}
			})
		})

		raced := readCachedPrompt(ctx, scanner, path, id, cfg)
		if raced.HasSuffix || raced.Disposition != DispositionIncomplete {
			t.Fatalf("raced=%+v want incomplete", raced)
		}
		if scanner.Cache.Len() != 0 {
			t.Fatalf("cache len=%d want 0", scanner.Cache.Len())
		}

		mfs.AfterRead(path, nil)
		recovered := readCachedPrompt(ctx, scanner, path, id, cfg)
		if !recovered.HasSuffix || recovered.Disposition != DispositionCandidateReady {
			t.Fatalf("recovered=%+v", recovered)
		}
		if got, ok := recoveredCachedReply(recovered.Suffix); !ok || got != "recovered synthetic reply" {
			t.Fatalf("got %q,%v", got, ok)
		}
	})

	t.Run("rename_during_cached_materialize", func(t *testing.T) {
		mfs := newMemRolloutFS()
		clk := portstest.NewFakeClock(1000)
		scanner := NewScanner(mfs, clk)
		path := "/tmp/rollout.jsonl"
		tmpPath := "/tmp/rollout-new.jsonl"
		mfs.writeFile(path, cachedPromptLog(fileLen))
		id := uniqueScanTestIdentity()

		initial := readCachedPrompt(ctx, scanner, path, id, cfg)
		if !initial.HasSuffix {
			t.Fatalf("initial=%+v", initial)
		}
		if st, ok := cachedEntryState(scanner.Cache, id); !ok || st != EntryReadyCandidate {
			t.Fatalf("cached state=%s,%v", st, ok)
		}

		newSent := []string{"replacement prompt"}
		newRows := rolloutUserMsg("2026-10-25T01:00:00Z", newSent[0]) + "\n" +
			rolloutTaskComplete("2026-10-25T01:00:05Z", "new renamed reply") + "\n"
		mfs.Seed(tmpPath, []byte(newRows), 0o600)

		var once sync.Once
		mfs.AfterRead(path, func() {
			once.Do(func() {
				if err := mfs.Rename(ctx, tmpPath, path); err != nil {
					panic(err)
				}
			})
		})

		raced := readCachedPrompt(ctx, scanner, path, id, cfg)
		if raced.HasSuffix || raced.Disposition != DispositionIncomplete {
			t.Fatalf("raced=%+v want incomplete", raced)
		}
		if scanner.Cache.Len() != 0 {
			t.Fatalf("cache len=%d want 0 after rename race", scanner.Cache.Len())
		}

		mfs.AfterRead(path, nil)
		sinceISO := "2026-10-25T00:59:00Z"
		got, ok := scanner.ReadInFlightSuffix(ctx, path, "bot-after", "run-after", newSent, sinceISO)
		if !ok {
			t.Fatal("expected suffix from renamed replacement file")
		}
		if reply, ok := CodexReplyForTurn(got, newSent, sinceISO); !ok || reply != "new renamed reply" {
			t.Fatalf("reply=%q,%v", reply, ok)
		}
	})
}
