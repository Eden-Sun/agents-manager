package codexrollout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	CodexRolloutScanChunkBytes   uint64 = 4 * 1024 * 1024
	MaxCodexRolloutScanBytes     uint64 = 128 * 1024 * 1024
	MaxCodexRolloutLineBytes     int    = 8 * 1024 * 1024
	codexRolloutCacheOverlapByte uint64 = uint64(MaxCodexRolloutLineBytes) + 1
	prefixAnchorBytes            uint64 = 4096
	negativeCacheCap             int    = 256
	negativeCacheTTL                    = 24 * 60 * 60 * time.Second
)

func sameFileInstance(a, b ports.FileInstance) bool {
	return a.Known && b.Known && a == b
}

func sameFileVersion(a, b ports.FileStat) bool {
	return sameFileInstance(a.Instance, b.Instance) && a == b
}

type ScanLimits struct {
	ChunkBytes        uint64
	MaxScanBytes      uint64
	MaxLineBytes      int
	CacheOverlapBytes uint64
	CacheCap          int
	CacheTTL          time.Duration
}

func DefaultScanLimits() ScanLimits {
	return ScanLimits{
		ChunkBytes:        CodexRolloutScanChunkBytes,
		MaxScanBytes:      MaxCodexRolloutScanBytes,
		MaxLineBytes:      MaxCodexRolloutLineBytes,
		CacheOverlapBytes: codexRolloutCacheOverlapByte,
		CacheCap:          negativeCacheCap,
		CacheTTL:          negativeCacheTTL,
	}
}

type ScanPurpose string

const (
	ScanPurposeInFlightPrompt   ScanPurpose = "in_flight_prompt"
	ScanPurposeHooklessComplete ScanPurpose = "hookless_complete"
)

type BoundaryKey struct {
	Purpose    ScanPurpose
	PromptHash [32]byte
}

type CacheIdentity struct {
	BotID    string
	RunID    string
	Since    string
	Boundary BoundaryKey
}

type byteAnchor struct {
	End    uint64
	Start  uint64
	Len    uint64
	SHA256 [32]byte
}

type prefixProof struct {
	NoMatchEnd uint64
	Anchor     byteAnchor
}

type observedEof struct {
	End    uint64
	Anchor byteAnchor
}

type candidateOffsets struct {
	FirstSeenMatch *uint64
	LatestMatch    *uint64
	LatestStart    *uint64
	LatestStarted  *uint64
	LastComplete   *uint64
	SuffixStart    *uint64
	Native         bool
}

type EntryState string

const (
	EntryNegativeNoCandidate      EntryState = "negative_no_candidate"
	EntryNegativePartialEof       EntryState = "negative_partial_eof"
	EntryPendingWaitingCompletion EntryState = "pending_waiting_completion"
	EntryReadyCandidate           EntryState = "ready_candidate"
	EntryIncompleteOverCap        EntryState = "incomplete_over_cap"
)

type negativeEntry struct {
	Identity  CacheIdentity
	Snapshot  ports.FileStat
	Prefix    prefixProof
	Observed  observedEof
	State     EntryState
	Candidate candidateOffsets
	ScannedAt ports.MonoTime
	WallUnix  int64
}

type NegativeCache struct {
	mu      sync.Mutex
	entries []negativeEntry
}

func NewNegativeCache() *NegativeCache {
	return &NegativeCache{}
}

type cachePlanKind string

const (
	planHit        cachePlanKind = "hit"
	planPendingHit cachePlanKind = "pending_hit"
	planReady      cachePlanKind = "ready"
	planScanFrom   cachePlanKind = "scan_from"
	planOverCapHit cachePlanKind = "over_cap_hit"
)

type cachePlan struct {
	Kind     cachePlanKind
	Floor    uint64
	Previous *negativeEntry
	OverCap  bool
}

func (c *NegativeCache) plan(identity CacheIdentity, snapshot ports.FileStat, now ports.MonoTime, limits ScanLimits) cachePlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.planLocked(identity, snapshot, now, limits)
}

func (c *NegativeCache) planLocked(identity CacheIdentity, snapshot ports.FileStat, now ports.MonoTime, limits ScanLimits) cachePlan {
	c.expireLocked(now, limits.CacheTTL)
	hasOtherRun := false
	for _, e := range c.entries {
		if e.Identity.BotID == identity.BotID && e.Identity.RunID != identity.RunID {
			hasOtherRun = true
			break
		}
	}
	if hasOtherRun {
		kept := c.entries[:0]
		for _, e := range c.entries {
			if e.Identity.BotID != identity.BotID {
				kept = append(kept, e)
			}
		}
		c.entries = kept
	}
	if !snapshot.Instance.Known {
		c.forgetLocked(identity)
		return cachePlan{Kind: planScanFrom}
	}
	var previous *negativeEntry
	for i := range c.entries {
		if c.entries[i].Identity == identity {
			cp := c.entries[i]
			previous = &cp
			break
		}
	}
	if previous == nil {
		if seed := c.seedLocked(identity, snapshot); seed != nil {
			return cachePlan{Kind: planScanFrom, Floor: saturatingSub(seed.Observed.End, limits.CacheOverlapBytes), Previous: seed}
		}
		return cachePlan{Kind: planScanFrom}
	}
	if sameFileInstance(previous.Snapshot.Instance, snapshot.Instance) && snapshot.Len == previous.Snapshot.Len {
		if !sameFileVersion(previous.Snapshot, snapshot) {
			c.forgetLocked(identity)
			return cachePlan{Kind: planScanFrom}
		}
		switch previous.State {
		case EntryNegativeNoCandidate, EntryNegativePartialEof:
			return cachePlan{Kind: planHit}
		case EntryPendingWaitingCompletion:
			return cachePlan{Kind: planPendingHit}
		case EntryReadyCandidate:
			return cachePlan{Kind: planReady, Previous: previous}
		case EntryIncompleteOverCap:
			return cachePlan{Kind: planOverCapHit}
		default:
			return cachePlan{Kind: planScanFrom}
		}
	}
	if sameFileInstance(previous.Snapshot.Instance, snapshot.Instance) && snapshot.Len > previous.Snapshot.Len {
		floor := saturatingSub(previous.Observed.End, limits.CacheOverlapBytes)
		if previous.State == EntryIncompleteOverCap {
			return cachePlan{Kind: planScanFrom, Floor: floor, OverCap: true}
		}
		return cachePlan{
			Kind:     planScanFrom,
			Floor:    floor,
			Previous: previous,
		}
	}
	c.forgetLocked(identity)
	return cachePlan{Kind: planScanFrom}
}

func (c *NegativeCache) seedLocked(identity CacheIdentity, snapshot ports.FileStat) *negativeEntry {
	since, ok := rstime.ParseRFC3339(identity.Since)
	if !ok {
		return nil
	}
	sinceSec, _ := since.Split()
	var best *negativeEntry
	for i := range c.entries {
		e := &c.entries[i]
		if e.Identity.BotID != identity.BotID || e.Identity.RunID != identity.RunID ||
			e.Identity.Boundary.Purpose != identity.Boundary.Purpose ||
			e.State == EntryIncompleteOverCap || e.WallUnix == 0 || e.WallUnix >= sinceSec ||
			!sameFileInstance(e.Snapshot.Instance, snapshot.Instance) || e.Snapshot.Len > snapshot.Len {
			continue
		}
		if best == nil || e.Observed.End > best.Observed.End {
			best = e
		}
	}
	if best == nil {
		return nil
	}
	return &negativeEntry{
		Identity:  identity,
		Snapshot:  best.Snapshot,
		Prefix:    prefixProof{NoMatchEnd: best.Observed.End, Anchor: best.Observed.Anchor},
		Observed:  best.Observed,
		State:     EntryNegativePartialEof,
		Candidate: candidateOffsets{LatestStarted: cloneU64Ptr(best.Candidate.LatestStarted)},
		ScannedAt: best.ScannedAt,
	}
}

func storeOverCap(cache *NegativeCache, identity CacheIdentity, before ports.FileStat, reader *countingReader, now ports.MonoTime, limits ScanLimits) ReadOutcome {
	cache.store(negativeEntry{
		Identity:  identity,
		Snapshot:  before,
		Observed:  observedEof{End: uint64(before.Len)},
		State:     EntryIncompleteOverCap,
		ScannedAt: now,
	}, now, limits)
	return outcomeNone(reader.bytesRead)
}

func (c *NegativeCache) store(entry negativeEntry, now ports.MonoTime, limits ScanLimits) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked(now, limits.CacheTTL)
	c.forgetLocked(entry.Identity)
	if limits.CacheCap == 0 || !entry.Snapshot.Instance.Known {
		return
	}
	if len(c.entries) >= limits.CacheCap {
		oldest := 0
		for i := 1; i < len(c.entries); i++ {
			if c.entries[i].ScannedAt < c.entries[oldest].ScannedAt {
				oldest = i
			}
		}
		last := len(c.entries) - 1
		c.entries[oldest] = c.entries[last]
		c.entries = c.entries[:last]
	}
	c.entries = append(c.entries, entry)
}

func (c *NegativeCache) storeObservation(
	identity CacheIdentity,
	snapshot ports.FileStat,
	prefix prefixProof,
	observed observedEof,
	state EntryState,
	candidate candidateOffsets,
	now ports.MonoTime,
	wallUnix int64,
	limits ScanLimits,
) {
	c.store(negativeEntry{
		Identity:  identity,
		Snapshot:  snapshot,
		Prefix:    prefix,
		Observed:  observed,
		State:     state,
		Candidate: candidate,
		ScannedAt: now,
		WallUnix:  wallUnix,
	}, now, limits)
}

func (c *NegativeCache) forget(identity CacheIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetLocked(identity)
}

func (c *NegativeCache) forgetLocked(identity CacheIdentity) {
	kept := c.entries[:0]
	for _, e := range c.entries {
		if e.Identity != identity {
			kept = append(kept, e)
		}
	}
	c.entries = kept
}

func (c *NegativeCache) expireLocked(now ports.MonoTime, ttl time.Duration) {
	kept := c.entries[:0]
	for _, e := range c.entries {
		elapsed := time.Duration(0)
		if now > e.ScannedAt {
			elapsed = time.Duration(now - e.ScannedAt)
		}
		if elapsed <= ttl {
			kept = append(kept, e)
		}
	}
	c.entries = kept
}

func (c *NegativeCache) EntryState(identity CacheIdentity) (EntryState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.Identity == identity {
			return e.State, true
		}
	}
	return "", false
}

func (c *NegativeCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

type chunk struct {
	start uint64
	bytes []byte
}

type countingReader struct {
	file      ports.FileHandle
	bytesRead uint64
}

func newCountingReader(file ports.FileHandle) *countingReader {
	return &countingReader{file: file}
}

func (c *countingReader) readExactAt(ctx context.Context, offset uint64, want int) ([]byte, error) {
	if want <= 0 {
		return nil, nil
	}
	if offset > uint64(math.MaxInt64) {
		return nil, fs.ErrInvalid
	}
	b, err := c.file.ReadAt(ctx, int64(offset), want)
	c.bytesRead += uint64(len(b))
	if err != nil {
		return nil, err
	}
	if len(b) != want {
		return nil, io.ErrUnexpectedEOF
	}
	return b, nil
}

type readSetErrorKind string

const (
	rsErrNone        readSetErrorKind = ""
	rsErrBudget      readSetErrorKind = "budget"
	rsErrLineTooLong readSetErrorKind = "line_too_long"
	rsErrIO          readSetErrorKind = "io"
)

type readSet struct {
	chunks    []chunk
	bytesRead uint64
	limits    ScanLimits
}

func newReadSet(limits ScanLimits) *readSet {
	return &readSet{limits: limits}
}

func readSetFromScan(scan *scanResult, limits ScanLimits) *readSet {
	rs := &readSet{limits: limits}
	for _, ch := range scan.chunks {
		rs.bytesRead += uint64(len(ch.bytes))
		cp := make([]byte, len(ch.bytes))
		copy(cp, ch.bytes)
		rs.chunks = append(rs.chunks, chunk{start: ch.start, bytes: cp})
	}
	return rs
}

func (rs *readSet) readRange(ctx context.Context, reader *countingReader, start, end uint64) readSetErrorKind {
	cursor := start
	for cursor < end {
		var coveredEnd uint64
		covered := false
		for _, ch := range rs.chunks {
			chEnd := ch.start + uint64(len(ch.bytes))
			if ch.start <= cursor && cursor < chEnd {
				coveredEnd = min(end, chEnd)
				covered = true
				break
			}
		}
		if covered {
			cursor = coveredEnd
			continue
		}
		nextChunk := end
		for _, ch := range rs.chunks {
			if ch.start > cursor && ch.start < nextChunk {
				nextChunk = ch.start
			}
		}
		readEnd := min(end, nextChunk)
		if limitEnd := saturatingAdd(cursor, rs.limits.ChunkBytes); limitEnd < readEnd {
			readEnd = limitEnd
		}
		readLen := saturatingSub(readEnd, cursor)
		if saturatingAdd(rs.bytesRead, readLen) > rs.limits.MaxScanBytes {
			return rsErrBudget
		}
		before := reader.bytesRead
		buf, err := reader.readExactAt(ctx, cursor, int(readLen))
		rs.bytesRead = saturatingAdd(rs.bytesRead, saturatingSub(reader.bytesRead, before))
		if err != nil {
			return rsErrIO
		}
		rs.chunks = append(rs.chunks, chunk{start: cursor, bytes: buf})
		cursor = readEnd
	}
	return rsErrNone
}

func (rs *readSet) bytes(start, end uint64) ([]byte, error) {
	expected := int(saturatingSub(end, start))
	sort.Slice(rs.chunks, func(i, j int) bool {
		return rs.chunks[i].start < rs.chunks[j].start
	})
	out := make([]byte, 0, expected)
	cursor := start
	for _, ch := range rs.chunks {
		chEnd := ch.start + uint64(len(ch.bytes))
		if chEnd <= cursor || ch.start >= end {
			continue
		}
		if ch.start > cursor {
			return nil, io.ErrUnexpectedEOF
		}
		from := int(saturatingSub(cursor, ch.start))
		through := int(saturatingSub(min(end, chEnd), ch.start))
		out = append(out, ch.bytes[from:through]...)
		cursor = min(chEnd, end)
		if cursor == end {
			break
		}
	}
	if cursor != end || len(out) != expected {
		return nil, io.ErrUnexpectedEOF
	}
	return out, nil
}

func (rs *readSet) suffix(start, end uint64) (string, error) {
	b, err := rs.bytes(start, end)
	if err != nil {
		return "", err
	}
	return lossyUTF8(b), nil
}

func (rs *readSet) anchor(end uint64) (byteAnchor, error) {
	start := saturatingSub(end, prefixAnchorBytes)
	b, err := rs.bytes(start, end)
	if err != nil {
		return byteAnchor{}, err
	}
	return byteAnchor{
		End:    end,
		Start:  start,
		Len:    uint64(len(b)),
		SHA256: sha256.Sum256(b),
	}, nil
}

type ScanDisposition string

const (
	DispositionNoCandidate      ScanDisposition = "no_candidate"
	DispositionPendingCandidate ScanDisposition = "pending_candidate"
	DispositionCandidateReady   ScanDisposition = "candidate_ready"
	DispositionIncomplete       ScanDisposition = "incomplete"
)

func scanEventKind(line string) (string, bool) {
	if !strings.Contains(line, "event_msg") {
		return "", false
	}
	v, ok := decodeJSON(line)
	if !ok {
		return "", false
	}
	return turnEventKind(v)
}

func isTaskStartedLine(line string) bool {
	kind, ok := scanEventKind(line)
	return ok && kind == "task_started"
}

func isNativeBoundaryLine(line string) bool {
	if !strings.Contains(line, "event_msg") {
		return false
	}
	v, ok := decodeJSON(line)
	if !ok {
		return false
	}
	return isNativeBoundaryValue(v)
}

func visitLines(
	data []byte,
	base uint64,
	skipFirstPartial bool,
	maxLineBytes int,
	visit func(offset uint64, line string, lineEnd uint64, terminated bool),
) readSetErrorKind {
	offset := 0
	if skipFirstPartial && base > 0 {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			if len(data) > maxLineBytes {
				return rsErrLineTooLong
			}
			return rsErrNone
		}
		if nl > maxLineBytes {
			return rsErrLineTooLong
		}
		offset = nl + 1
	}
	for offset < len(data) {
		lineStart := offset
		rel := bytes.IndexByte(data[offset:], '\n')
		if rel < 0 {
			if len(data)-lineStart > maxLineBytes {
				return rsErrLineTooLong
			}
			visit(base+uint64(lineStart), lossyUTF8(data[lineStart:]), base+uint64(len(data)), false)
			break
		}
		end := offset + rel
		if end-lineStart > maxLineBytes {
			return rsErrLineTooLong
		}
		visit(base+uint64(lineStart), lossyUTF8(data[lineStart:end]), base+uint64(end)+1, true)
		offset = end + 1
	}
	return rsErrNone
}

type recordSummary struct {
	firstMatch               *uint64
	latestMatch              *uint64
	firstStartBeforeMatch    *uint64
	latestStartBeforeMatch   *uint64
	latestCompleteAfterMatch *uint64
	latestComplete           *uint64
	hasCompleteAfterMatch    bool
	hasNativeAfterMatch      bool
	latestStarted            *uint64
	sealedPrefixEnd          uint64
}

func summarizeRange(
	ctx context.Context,
	reader *countingReader,
	rs *readSet,
	start, end uint64,
	limits ScanLimits,
	purpose ScanPurpose,
	seedLatestStarted *uint64,
	isCandidate func(string) bool,
) (recordSummary, readSetErrorKind) {
	if errKind := rs.readRange(ctx, reader, start, end); errKind != rsErrNone {
		return recordSummary{}, errKind
	}
	data, err := rs.bytes(start, end)
	if err != nil {
		return recordSummary{}, rsErrIO
	}
	summary := recordSummary{
		latestStarted:   cloneU64Ptr(seedLatestStarted),
		sealedPrefixEnd: start,
	}
	mostRecentStart := cloneU64Ptr(seedLatestStarted)
	errKind := visitLines(data, start, start > 0, limits.MaxLineBytes, func(offset uint64, line string, lineEnd uint64, terminated bool) {
		if terminated {
			summary.sealedPrefixEnd = lineEnd
		}
		kind, kindOK := scanEventKind(line)
		isComplete := kindOK && kind == "task_complete"
		isStarted := kindOK && kind == "task_started"
		nativeMarker := isNativeBoundaryLine(line)
		if isComplete {
			summary.latestComplete = u64Ptr(offset)
		}
		if isStarted {
			if mostRecentStart == nil || offset > *mostRecentStart {
				mostRecentStart = u64Ptr(offset)
				summary.latestStarted = u64Ptr(offset)
			}
		}
		if isCandidate(line) {
			if summary.firstMatch == nil {
				summary.firstMatch = u64Ptr(offset)
				summary.firstStartBeforeMatch = cloneU64Ptr(mostRecentStart)
			}
			summary.latestMatch = u64Ptr(offset)
			summary.latestStartBeforeMatch = cloneU64Ptr(mostRecentStart)
			if purpose == ScanPurposeHooklessComplete && isComplete {
				summary.latestCompleteAfterMatch = u64Ptr(offset)
				summary.hasCompleteAfterMatch = true
			} else {
				summary.latestCompleteAfterMatch = nil
				summary.hasCompleteAfterMatch = false
			}
			summary.hasNativeAfterMatch = nativeMarker
		} else if summary.latestMatch != nil {
			if isComplete {
				summary.latestCompleteAfterMatch = u64Ptr(offset)
				summary.hasCompleteAfterMatch = true
			}
			if nativeMarker {
				summary.hasNativeAfterMatch = true
			}
		}
	})
	if errKind != rsErrNone {
		return recordSummary{}, errKind
	}
	return summary, rsErrNone
}

type StopReason string

const (
	StopCandidate           StopReason = "candidate"
	StopCompleteNoCandidate StopReason = "complete_no_candidate"
	StopScanLimit           StopReason = "scan_limit"
	StopLineTooLong         StopReason = "line_too_long"
)

type scanResult struct {
	suffix          *string
	candidateOffset *uint64
	bytesScanned    uint64
	chunksRead      int
	chunks          []chunk
	complete        bool
	stop            StopReason
}

type ReadOutcome struct {
	Suffix      string
	HasSuffix   bool
	Disposition ScanDisposition
	BytesRead   uint64
	ChunksRead  int
}

func outcomeNone(bytesRead uint64) ReadOutcome {
	return ReadOutcome{Disposition: DispositionIncomplete, BytesRead: bytesRead}
}

func outcomePending(bytesRead uint64) ReadOutcome {
	return ReadOutcome{Disposition: DispositionPendingCandidate, BytesRead: bytesRead}
}

func outcomeNoCandidate(bytesRead uint64) ReadOutcome {
	return ReadOutcome{Disposition: DispositionNoCandidate, BytesRead: bytesRead}
}

func scanFromTail(
	ctx context.Context,
	reader *countingReader,
	fileLen, floor uint64,
	limits ScanLimits,
	isCandidate func(string) bool,
) (scanResult, error) {
	cursor := fileLen
	var bytesScanned uint64
	var chunks []chunk
	var lineReversed []byte

	for cursor > floor {
		remaining := saturatingSub(limits.MaxScanBytes, bytesScanned)
		if remaining == 0 {
			return scanResult{
				bytesScanned: bytesScanned,
				chunksRead:   len(chunks),
				chunks:       chunks,
				complete:     false,
				stop:         StopScanLimit,
			}, nil
		}
		chunkLen := min(limits.ChunkBytes, min(cursor-floor, remaining))
		start := cursor - chunkLen
		buf, err := reader.readExactAt(ctx, start, int(chunkLen))
		if err != nil {
			return scanResult{}, err
		}
		bytesScanned += chunkLen
		chunks = append(chunks, chunk{start: start, bytes: buf})

		for index := len(buf) - 1; index >= 0; index-- {
			b := buf[index]
			offset := start + uint64(index)
			if b == '\n' {
				if len(lineReversed) > 0 {
					slices.Reverse(lineReversed)
					line := lossyUTF8(lineReversed)
					if isCandidate(line) {
						candOff := offset + 1
						suffix, err := suffixFromChunks(chunks, candOff, fileLen)
						if err != nil {
							return scanResult{}, err
						}
						return scanResult{
							suffix:          &suffix,
							candidateOffset: &candOff,
							bytesScanned:    bytesScanned,
							chunksRead:      len(chunks),
							chunks:          chunks,
							complete:        false,
							stop:            StopCandidate,
						}, nil
					}
					lineReversed = lineReversed[:0]
				}
			} else {
				if len(lineReversed) >= limits.MaxLineBytes {
					return scanResult{
						bytesScanned: bytesScanned,
						chunksRead:   len(chunks),
						chunks:       chunks,
						complete:     false,
						stop:         StopLineTooLong,
					}, nil
				}
				lineReversed = append(lineReversed, b)
			}
		}
		cursor = start
	}

	if floor == 0 && len(lineReversed) > 0 {
		slices.Reverse(lineReversed)
		line := lossyUTF8(lineReversed)
		if isCandidate(line) {
			suffix, err := suffixFromChunks(chunks, 0, fileLen)
			if err != nil {
				return scanResult{}, err
			}
			zero := uint64(0)
			return scanResult{
				suffix:          &suffix,
				candidateOffset: &zero,
				bytesScanned:    bytesScanned,
				chunksRead:      len(chunks),
				chunks:          chunks,
				complete:        false,
				stop:            StopCandidate,
			}, nil
		}
	}

	scanLimitReached := cursor > floor && bytesScanned >= limits.MaxScanBytes
	stop := StopCompleteNoCandidate
	if scanLimitReached {
		stop = StopScanLimit
	}
	return scanResult{
		bytesScanned: bytesScanned,
		chunksRead:   len(chunks),
		chunks:       chunks,
		complete:     !scanLimitReached,
		stop:         stop,
	}, nil
}

func currentSnapshot(ctx context.Context, files ports.LocalFS, path string, file ports.FileHandle) (ports.FileStat, error) {
	opened, err := file.Stat(ctx)
	if err != nil {
		return ports.FileStat{}, err
	}
	if opened.Len < 0 {
		return ports.FileStat{}, errors.New("negative rollout file length")
	}
	named, err := files.StatIdentity(ctx, path)
	if err != nil {
		return ports.FileStat{}, err
	}
	if opened != named {
		return ports.FileStat{}, errors.New("rollout path changed during scan")
	}
	return opened, nil
}

func scanOpenFile(
	ctx context.Context,
	fs ports.LocalFS,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	plan cachePlan,
	limits ScanLimits,
	isCandidate func(string) bool,
) (scanResult, error) {
	var floor uint64
	switch plan.Kind {
	case planHit, planPendingHit:
		after, err := currentSnapshot(ctx, fs, path, file)
		if err != nil {
			return scanResult{}, err
		}
		if !sameFileVersion(before, after) {
			return scanResult{}, errors.New("rollout changed during cache check")
		}
		return scanResult{
			complete: true,
			stop:     StopCompleteNoCandidate,
		}, nil
	case planReady:
		if plan.Previous != nil && plan.Previous.Candidate.LatestMatch != nil {
			floor = *plan.Previous.Candidate.LatestMatch
		}
	case planOverCapHit:
		return scanResult{}, errors.New("an over-cap cache hit is answered without scanning")
	case planScanFrom:
		floor = plan.Floor
	default:
		floor = plan.Floor
	}

	result, err := scanFromTail(ctx, reader, uint64(before.Len), floor, limits, isCandidate)
	if err != nil {
		return scanResult{}, err
	}
	after, err := currentSnapshot(ctx, fs, path, file)
	if err != nil {
		return scanResult{}, err
	}
	if before != after {
		return scanResult{}, errors.New("rollout changed during scan")
	}
	return result, nil
}

func suffixFromChunks(chunks []chunk, start, fileLen uint64) (string, error) {
	expected := int(saturatingSub(fileLen, start))
	bytesOut := make([]byte, 0, expected)
	for i := len(chunks) - 1; i >= 0; i-- {
		ch := chunks[i]
		end := ch.start + uint64(len(ch.bytes))
		if end <= start {
			continue
		}
		from := int(saturatingSub(start, ch.start))
		bytesOut = append(bytesOut, ch.bytes[from:]...)
	}
	if len(bytesOut) != expected {
		return "", io.ErrUnexpectedEOF
	}
	return lossyUTF8(bytesOut), nil
}

func PromptHash(sent []string) [32]byte {
	h := sha256.New()
	var lenBuf [8]byte
	for _, text := range sent {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(text)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(text))
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func boundaryPurpose(identity CacheIdentity) ScanPurpose {
	return identity.Boundary.Purpose
}

type Scanner struct {
	FS     ports.LocalFS
	Cache  *NegativeCache
	Clock  ports.Clock
	Limits ScanLimits
}

func NewScanner(fs ports.LocalFS, clock ports.Clock) *Scanner {
	return &Scanner{
		FS:     fs,
		Cache:  NewNegativeCache(),
		Clock:  clock,
		Limits: DefaultScanLimits(),
	}
}

func (s *Scanner) ReadInFlightSuffix(ctx context.Context, path, botID, runID string, sent []string, sinceISO string) (string, bool) {
	since, ok := rstime.ParseRFC3339(sinceISO)
	if !ok {
		return "", false
	}
	identity := CacheIdentity{
		BotID:    botID,
		RunID:    runID,
		Since:    sinceISO,
		Boundary: BoundaryKey{Purpose: ScanPurposeInFlightPrompt, PromptHash: PromptHash(sent)},
	}
	out := s.ReadSuffixWith(ctx, path, identity, s.Limits, func(line string) bool {
		return IsTurnPromptCandidate(line, sent, since)
	})
	return out.Suffix, out.HasSuffix
}

func (s *Scanner) ReadHooklessSuffix(ctx context.Context, path, botID, runID, sinceISO string) (string, bool) {
	since, ok := rstime.ParseRFC3339(sinceISO)
	if !ok {
		return "", false
	}
	identity := CacheIdentity{
		BotID:    botID,
		RunID:    runID,
		Since:    sinceISO,
		Boundary: BoundaryKey{Purpose: ScanPurposeHooklessComplete},
	}
	out := s.ReadSuffixWith(ctx, path, identity, s.Limits, func(line string) bool {
		return IsTaskCompleteCandidate(line, since)
	})
	return out.Suffix, out.HasSuffix
}

func (s *Scanner) ReadSuffixWith(
	ctx context.Context,
	path string,
	identity CacheIdentity,
	limits ScanLimits,
	isCandidate func(string) bool,
) ReadOutcome {
	if s.FS == nil || s.Clock == nil {
		return outcomeNone(0)
	}
	cache := s.Cache
	if cache == nil {
		cache = NewNegativeCache()
	}
	file, err := s.FS.OpenRegular(ctx, path)
	if err != nil {
		return outcomeNone(0)
	}
	defer file.Close()

	reader := newCountingReader(file)
	before, err := currentSnapshot(ctx, s.FS, path, file)
	if err != nil {
		cache.forget(identity)
		return outcomeNone(reader.bytesRead)
	}
	now := s.Clock.MonoNow()
	plan := cache.plan(identity, before, now, limits)
	purpose := boundaryPurpose(identity)
	switch plan.Kind {
	case planHit:
		return s.stableCacheReturn(ctx, cache, path, file, reader, before, identity, DispositionNoCandidate)
	case planPendingHit:
		return s.stableCacheReturn(ctx, cache, path, file, reader, before, identity, DispositionPendingCandidate)
	case planReady:
		return s.materializeReady(ctx, cache, path, file, reader, before, *plan.Previous, limits)
	case planOverCapHit:
		return s.stableCacheReturn(ctx, cache, path, file, reader, before, identity, DispositionIncomplete)
	case planScanFrom:
		if plan.Previous != nil {
			return s.appendObservation(ctx, cache, path, file, reader, before, identity, *plan.Previous, purpose, now, limits, isCandidate)
		}
	}
	if purpose == ScanPurposeInFlightPrompt && uint64(before.Len) > limits.MaxScanBytes {
		return outcomeNone(reader.bytesRead)
	}

	result, err := scanOpenFile(ctx, s.FS, path, file, reader, before, plan, limits, isCandidate)
	if err != nil {
		cache.forget(identity)
		return outcomeNone(reader.bytesRead)
	}
	switch result.stop {
	case StopCompleteNoCandidate:
		if plan.OverCap {
			return storeOverCap(cache, identity, before, reader, now, limits)
		}
		if result.complete {
			rs := readSetFromScan(&result, limits)
			return s.fullObservation(ctx, cache, path, file, reader, before, identity, purpose, rs, now, limits, isCandidate)
		}
		return failedClosed(cache, identity, reader)
	case StopScanLimit:
		return storeOverCap(cache, identity, before, reader, now, limits)
	case StopLineTooLong:
		return failedClosed(cache, identity, reader)
	case StopCandidate:
	default:
		return failedClosed(cache, identity, reader)
	}

	candidateOffset := uint64(0)
	if result.candidateOffset != nil {
		candidateOffset = *result.candidateOffset
	}
	rs := readSetFromScan(&result, limits)
	switch purpose {
	case ScanPurposeInFlightPrompt:
		return s.fullObservation(ctx, cache, path, file, reader, before, identity, purpose, rs, now, limits, isCandidate)
	case ScanPurposeHooklessComplete:
		start, errKind := nearestStartedBefore(ctx, reader, rs, candidateOffset, limits)
		if errKind != rsErrNone {
			return failedClosed(cache, identity, reader)
		}
		suffixStart := candidateOffset
		if start != nil {
			suffixStart = *start
		}
		beforeLen := uint64(before.Len)
		suffix, err := rs.suffix(suffixStart, beforeLen)
		if err != nil {
			return failedClosed(cache, identity, reader)
		}
		nativeMarker := slices.ContainsFunc(splitLines(suffix), isNativeBoundaryLine)
		if nativeMarker && start == nil {
			return failedClosed(cache, identity, reader)
		}
		cand := candidateOffsets{
			FirstSeenMatch: u64Ptr(candidateOffset),
			LatestMatch:    u64Ptr(candidateOffset),
			LatestStart:    cloneU64Ptr(start),
			LatestStarted:  cloneU64Ptr(start),
			LastComplete:   u64Ptr(candidateOffset),
			SuffixStart:    u64Ptr(suffixStart),
			Native:         nativeMarker,
		}
		if !s.commitReadSetEntry(ctx, cache, path, file, reader, before, identity, rs, 0, EntryReadyCandidate, cand, now, limits) {
			return failedClosed(cache, identity, reader)
		}
		return ReadOutcome{
			Suffix:      suffix,
			HasSuffix:   true,
			Disposition: DispositionCandidateReady,
			BytesRead:   reader.bytesRead,
			ChunksRead:  len(rs.chunks),
		}
	default:
		return failedClosed(cache, identity, reader)
	}
}

func failedClosed(cache *NegativeCache, identity CacheIdentity, reader *countingReader) ReadOutcome {
	cache.forget(identity)
	return outcomeNone(reader.bytesRead)
}

func (s *Scanner) stableCacheReturn(
	ctx context.Context,
	cache *NegativeCache,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	identity CacheIdentity,
	disposition ScanDisposition,
) ReadOutcome {
	after, err := currentSnapshot(ctx, s.FS, path, file)
	if err != nil || !sameFileVersion(before, after) {
		return failedClosed(cache, identity, reader)
	}
	switch disposition {
	case DispositionNoCandidate:
		return outcomeNoCandidate(reader.bytesRead)
	case DispositionPendingCandidate:
		return outcomePending(reader.bytesRead)
	case DispositionCandidateReady, DispositionIncomplete:
		return outcomeNone(reader.bytesRead)
	default:
		return outcomeNone(reader.bytesRead)
	}
}

func (s *Scanner) materializeReady(
	ctx context.Context,
	cache *NegativeCache,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	entry negativeEntry,
	limits ScanLimits,
) ReadOutcome {
	if entry.Candidate.SuffixStart == nil {
		return failedClosed(cache, entry.Identity, reader)
	}
	start := *entry.Candidate.SuffixStart
	beforeLen := uint64(before.Len)
	rs := newReadSet(limits)
	if rs.readRange(ctx, reader, start, beforeLen) != rsErrNone {
		return failedClosed(cache, entry.Identity, reader)
	}
	after, err := currentSnapshot(ctx, s.FS, path, file)
	if err != nil || !sameFileVersion(before, after) {
		return failedClosed(cache, entry.Identity, reader)
	}
	suffix, err := rs.suffix(start, beforeLen)
	if err != nil {
		return failedClosed(cache, entry.Identity, reader)
	}
	return ReadOutcome{
		Suffix:      suffix,
		HasSuffix:   true,
		Disposition: DispositionCandidateReady,
		BytesRead:   reader.bytesRead,
		ChunksRead:  len(rs.chunks),
	}
}

func (s *Scanner) commitReadSetEntry(
	ctx context.Context,
	cache *NegativeCache,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	identity CacheIdentity,
	rs *readSet,
	x uint64,
	state EntryState,
	candidate candidateOffsets,
	now ports.MonoTime,
	limits ScanLimits,
) bool {
	beforeLen := uint64(before.Len)
	if rs.readRange(ctx, reader, saturatingSub(x, prefixAnchorBytes), x) != rsErrNone {
		return false
	}
	if rs.readRange(ctx, reader, saturatingSub(beforeLen, prefixAnchorBytes), beforeLen) != rsErrNone {
		return false
	}
	after, err := currentSnapshot(ctx, s.FS, path, file)
	if err != nil || before != after {
		return false
	}
	prefixAnchor, err := rs.anchor(x)
	if err != nil {
		return false
	}
	eofAnchor, err := rs.anchor(beforeLen)
	if err != nil {
		return false
	}
	cache.storeObservation(
		identity,
		before,
		prefixProof{NoMatchEnd: x, Anchor: prefixAnchor},
		observedEof{End: beforeLen, Anchor: eofAnchor},
		state,
		candidate,
		now,
		s.Clock.Now().Unix(),
		limits,
	)
	return true
}

func (s *Scanner) finishFullObservation(
	ctx context.Context,
	cache *NegativeCache,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	identity CacheIdentity,
	purpose ScanPurpose,
	summary recordSummary,
	rs *readSet,
	now ports.MonoTime,
	limits ScanLimits,
) ReadOutcome {
	beforeLen := uint64(before.Len)
	if summary.latestMatch == nil {
		cand := candidateOffsets{
			LatestStarted: cloneU64Ptr(summary.latestStarted),
		}
		state := EntryNegativePartialEof
		if summary.sealedPrefixEnd == beforeLen {
			state = EntryNegativeNoCandidate
		}
		if !s.commitReadSetEntry(ctx, cache, path, file, reader, before, identity, rs, summary.sealedPrefixEnd, state, cand, now, limits) {
			return failedClosed(cache, identity, reader)
		}
		return outcomeNoCandidate(reader.bytesRead)
	}

	latestMatch := *summary.latestMatch
	if summary.hasNativeAfterMatch {
		switch purpose {
		case ScanPurposeInFlightPrompt:
			if summary.firstStartBeforeMatch == nil && summary.latestStartBeforeMatch == nil {
				return failedClosed(cache, identity, reader)
			}
		case ScanPurposeHooklessComplete:
			if summary.latestStartBeforeMatch == nil {
				return failedClosed(cache, identity, reader)
			}
		}
	}

	hasCompletion := purpose == ScanPurposeHooklessComplete || summary.hasCompleteAfterMatch
	if purpose == ScanPurposeInFlightPrompt && !hasCompletion {
		first := latestMatch
		if summary.firstMatch != nil {
			first = *summary.firstMatch
		}
		firstStart := summary.firstStartBeforeMatch
		suffixStart := first
		if firstStart != nil && *firstStart < suffixStart {
			suffixStart = *firstStart
		}
		cand := candidateOffsets{
			FirstSeenMatch: u64Ptr(first),
			LatestMatch:    u64Ptr(latestMatch),
			LatestStart:    cloneU64Ptr(summary.latestStartBeforeMatch),
			LatestStarted:  cloneU64Ptr(summary.latestStarted),
			SuffixStart:    u64Ptr(suffixStart),
			Native:         firstStart != nil || summary.latestStartBeforeMatch != nil || summary.hasNativeAfterMatch,
		}
		if !s.commitReadSetEntry(ctx, cache, path, file, reader, before, identity, rs, first, EntryPendingWaitingCompletion, cand, now, limits) {
			return failedClosed(cache, identity, reader)
		}
		return outcomePending(reader.bytesRead)
	}

	first := latestMatch
	if summary.firstMatch != nil {
		first = *summary.firstMatch
	}
	associatedStart := summary.firstStartBeforeMatch
	if purpose == ScanPurposeHooklessComplete {
		associatedStart = summary.latestStartBeforeMatch
	}
	native := summary.hasNativeAfterMatch || associatedStart != nil || summary.latestStartBeforeMatch != nil
	var suffixStart uint64
	switch {
	case purpose == ScanPurposeHooklessComplete:
		if associatedStart != nil {
			suffixStart = *associatedStart
		} else {
			suffixStart = latestMatch
		}
	case native:
		suffixStart = first
		if associatedStart != nil && *associatedStart < suffixStart {
			suffixStart = *associatedStart
		}
	default:
		suffixStart = latestMatch
	}
	suffix, err := rs.suffix(suffixStart, beforeLen)
	if err != nil {
		return failedClosed(cache, identity, reader)
	}
	lastComplete := cloneU64Ptr(summary.latestCompleteAfterMatch)
	if lastComplete == nil && purpose == ScanPurposeHooklessComplete {
		lastComplete = u64Ptr(latestMatch)
	}
	cand := candidateOffsets{
		FirstSeenMatch: u64Ptr(first),
		LatestMatch:    u64Ptr(latestMatch),
		LatestStart:    cloneU64Ptr(summary.latestStartBeforeMatch),
		LatestStarted:  cloneU64Ptr(summary.latestStarted),
		LastComplete:   lastComplete,
		SuffixStart:    u64Ptr(suffixStart),
		Native:         native,
	}
	x := first
	if purpose != ScanPurposeInFlightPrompt && summary.sealedPrefixEnd < x {
		x = summary.sealedPrefixEnd
	}
	if !s.commitReadSetEntry(ctx, cache, path, file, reader, before, identity, rs, x, EntryReadyCandidate, cand, now, limits) {
		return failedClosed(cache, identity, reader)
	}
	return ReadOutcome{
		Suffix:      suffix,
		HasSuffix:   true,
		Disposition: DispositionCandidateReady,
		BytesRead:   reader.bytesRead,
		ChunksRead:  len(rs.chunks),
	}
}

func nearestStartedBefore(
	ctx context.Context,
	reader *countingReader,
	rs *readSet,
	cursor uint64,
	limits ScanLimits,
) (*uint64, readSetErrorKind) {
	var reversed []byte
	for cursor > 0 {
		start := saturatingSub(cursor, limits.ChunkBytes)
		if errKind := rs.readRange(ctx, reader, start, cursor); errKind != rsErrNone {
			return nil, errKind
		}
		data, err := rs.bytes(start, cursor)
		if err != nil {
			return nil, rsErrIO
		}
		for index := len(data) - 1; index >= 0; index-- {
			b := data[index]
			offset := start + uint64(index)
			if b == '\n' {
				if len(reversed) > 0 {
					if len(reversed) > limits.MaxLineBytes {
						return nil, rsErrLineTooLong
					}
					slices.Reverse(reversed)
					if isTaskStartedLine(lossyUTF8(reversed)) {
						return u64Ptr(offset + 1), rsErrNone
					}
					reversed = reversed[:0]
				}
			} else {
				if len(reversed) >= limits.MaxLineBytes {
					return nil, rsErrLineTooLong
				}
				reversed = append(reversed, b)
			}
		}
		cursor = start
	}
	if len(reversed) > 0 {
		slices.Reverse(reversed)
		if isTaskStartedLine(lossyUTF8(reversed)) {
			return u64Ptr(0), rsErrNone
		}
	}
	return nil, rsErrNone
}

func (s *Scanner) fullObservation(
	ctx context.Context,
	cache *NegativeCache,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	identity CacheIdentity,
	purpose ScanPurpose,
	rs *readSet,
	now ports.MonoTime,
	limits ScanLimits,
	isCandidate func(string) bool,
) ReadOutcome {
	summary, errKind := summarizeRange(ctx, reader, rs, 0, uint64(before.Len), limits, purpose, nil, isCandidate)
	if errKind != rsErrNone {
		return failedClosed(cache, identity, reader)
	}
	return s.finishFullObservation(ctx, cache, path, file, reader, before, identity, purpose, summary, rs, now, limits)
}

func (s *Scanner) appendObservation(
	ctx context.Context,
	cache *NegativeCache,
	path string,
	file ports.FileHandle,
	reader *countingReader,
	before ports.FileStat,
	identity CacheIdentity,
	previous negativeEntry,
	purpose ScanPurpose,
	now ports.MonoTime,
	limits ScanLimits,
	isCandidate func(string) bool,
) ReadOutcome {
	beforeLen := uint64(before.Len)
	rs := newReadSet(limits)
	deltaStart := saturatingSub(previous.Observed.End, limits.CacheOverlapBytes)
	if rs.readRange(ctx, reader, deltaStart, beforeLen) != rsErrNone {
		return failedClosed(cache, identity, reader)
	}
	if rs.readRange(ctx, reader, previous.Prefix.Anchor.Start, previous.Prefix.Anchor.End) != rsErrNone ||
		rs.readRange(ctx, reader, previous.Observed.Anchor.Start, previous.Observed.Anchor.End) != rsErrNone {
		return failedClosed(cache, identity, reader)
	}
	prefixAnchor, err1 := rs.anchor(previous.Prefix.NoMatchEnd)
	eofAnchor, err2 := rs.anchor(previous.Observed.End)
	anchorsMatch := err1 == nil && err2 == nil && prefixAnchor == previous.Prefix.Anchor && eofAnchor == previous.Observed.Anchor
	after, err := currentSnapshot(ctx, s.FS, path, file)
	if err != nil || before != after {
		return failedClosed(cache, identity, reader)
	}
	if !anchorsMatch {
		cache.forget(identity)
		return s.fullObservation(ctx, cache, path, file, reader, before, identity, purpose, rs, now, limits, isCandidate)
	}

	summary, errKind := summarizeRange(ctx, reader, rs, deltaStart, beforeLen, limits, purpose, previous.Candidate.LatestStarted, isCandidate)
	if errKind != rsErrNone {
		return failedClosed(cache, identity, reader)
	}

	old := previous.Candidate
	firstSeenMatch := minU64Ptr(old.FirstSeenMatch, summary.firstMatch)
	latestMatch := maxU64Ptr(old.LatestMatch, summary.latestMatch)
	latestStarted := maxU64Ptr(old.LatestStarted, summary.latestStarted)
	latestStart := cloneU64Ptr(old.LatestStart)
	if summary.latestMatch != nil && latestMatch != nil && *summary.latestMatch == *latestMatch {
		if summary.latestStartBeforeMatch != nil {
			latestStart = cloneU64Ptr(summary.latestStartBeforeMatch)
		}
	}
	latestComplete := maxU64Ptr(old.LastComplete, summary.latestComplete)
	var completionAfterMatch *uint64
	if latestMatch != nil && latestComplete != nil && *latestComplete > *latestMatch {
		completionAfterMatch = cloneU64Ptr(latestComplete)
	}

	var state EntryState
	switch purpose {
	case ScanPurposeHooklessComplete:
		if latestMatch != nil {
			state = EntryReadyCandidate
		} else if summary.sealedPrefixEnd == beforeLen {
			state = EntryNegativeNoCandidate
		} else {
			state = EntryNegativePartialEof
		}
	case ScanPurposeInFlightPrompt:
		switch {
		case latestMatch == nil && summary.sealedPrefixEnd == beforeLen:
			state = EntryNegativeNoCandidate
		case latestMatch == nil:
			state = EntryNegativePartialEof
		case completionAfterMatch != nil:
			state = EntryReadyCandidate
		default:
			state = EntryPendingWaitingCompletion
		}
	}

	var lastComplete *uint64
	if purpose == ScanPurposeHooklessComplete {
		lastComplete = cloneU64Ptr(latestMatch)
	} else if completionAfterMatch != nil {
		lastComplete = cloneU64Ptr(completionAfterMatch)
	} else if state == EntryReadyCandidate {
		lastComplete = cloneU64Ptr(old.LastComplete)
	}
	cand := candidateOffsets{
		FirstSeenMatch: firstSeenMatch,
		LatestMatch:    latestMatch,
		LatestStart:    latestStart,
		LatestStarted:  latestStarted,
		LastComplete:   lastComplete,
		SuffixStart:    cloneU64Ptr(old.SuffixStart),
		Native:         old.Native || summary.hasNativeAfterMatch || latestStart != nil,
	}

	newerMatch := (old.LatestMatch == nil && latestMatch != nil) ||
		(old.LatestMatch != nil && latestMatch != nil && *latestMatch > *old.LatestMatch)
	if state != EntryNegativeNoCandidate && state != EntryNegativePartialEof &&
		(cand.SuffixStart == nil || (purpose == ScanPurposeHooklessComplete && newerMatch)) {
		var first uint64
		if purpose == ScanPurposeHooklessComplete {
			if cand.LatestMatch != nil {
				first = *cand.LatestMatch
			}
		} else if cand.FirstSeenMatch != nil {
			first = *cand.FirstSeenMatch
		} else if cand.LatestMatch != nil {
			first = *cand.LatestMatch
		}
		var start *uint64
		if purpose == ScanPurposeHooklessComplete {
			if cand.LatestMatch != nil {
				sOff, errKind := nearestStartedBefore(ctx, reader, rs, *cand.LatestMatch, limits)
				if errKind != rsErrNone {
					return failedClosed(cache, identity, reader)
				}
				start = sOff
			}
		} else {
			start = firstNonNilU64(summary.firstStartBeforeMatch, summary.latestStartBeforeMatch, cand.LatestStart)
		}
		if summary.hasNativeAfterMatch && start == nil {
			return failedClosed(cache, identity, reader)
		}
		if start != nil {
			cand.Native = true
			if *start < first {
				first = *start
			}
		}
		cand.SuffixStart = u64Ptr(first)
	}

	oldX := previous.Prefix.NoMatchEnd
	var x uint64
	switch state {
	case EntryNegativeNoCandidate, EntryNegativePartialEof:
		x = min(max(oldX, summary.sealedPrefixEnd), beforeLen)
	case EntryPendingWaitingCompletion, EntryReadyCandidate:
		x = oldX
		if cand.FirstSeenMatch != nil && *cand.FirstSeenMatch < x {
			x = *cand.FirstSeenMatch
		}
	case EntryIncompleteOverCap:
		return failedClosed(cache, identity, reader)
	}

	var suffix string
	var hasSuffix bool
	if state == EntryReadyCandidate {
		if cand.SuffixStart == nil {
			return failedClosed(cache, identity, reader)
		}
		if rs.readRange(ctx, reader, *cand.SuffixStart, beforeLen) != rsErrNone {
			return failedClosed(cache, identity, reader)
		}
		sVal, err := rs.suffix(*cand.SuffixStart, beforeLen)
		if err != nil {
			return failedClosed(cache, identity, reader)
		}
		suffix = sVal
		hasSuffix = true
	}

	if !s.commitReadSetEntry(ctx, cache, path, file, reader, before, identity, rs, x, state, cand, now, limits) {
		return failedClosed(cache, identity, reader)
	}
	switch state {
	case EntryNegativeNoCandidate, EntryNegativePartialEof:
		return outcomeNoCandidate(reader.bytesRead)
	case EntryPendingWaitingCompletion:
		return outcomePending(reader.bytesRead)
	case EntryReadyCandidate:
		return ReadOutcome{
			Suffix:      suffix,
			HasSuffix:   hasSuffix,
			Disposition: DispositionCandidateReady,
			BytesRead:   reader.bytesRead,
			ChunksRead:  len(rs.chunks),
		}
	case EntryIncompleteOverCap:
		return outcomeNone(reader.bytesRead)
	default:
		return outcomeNone(reader.bytesRead)
	}
}

func saturatingSub(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

func saturatingAdd(a, b uint64) uint64 {
	if ^uint64(0)-a < b {
		return ^uint64(0)
	}
	return a + b
}

func u64Ptr(v uint64) *uint64 {
	return &v
}

func cloneU64Ptr(p *uint64) *uint64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func minU64Ptr(a, b *uint64) *uint64 {
	if a == nil {
		return cloneU64Ptr(b)
	}
	if b == nil {
		return cloneU64Ptr(a)
	}
	if *a <= *b {
		return cloneU64Ptr(a)
	}
	return cloneU64Ptr(b)
}

func maxU64Ptr(a, b *uint64) *uint64 {
	if a == nil {
		return cloneU64Ptr(b)
	}
	if b == nil {
		return cloneU64Ptr(a)
	}
	if *a >= *b {
		return cloneU64Ptr(a)
	}
	return cloneU64Ptr(b)
}

func firstNonNilU64(ptrs ...*uint64) *uint64 {
	for _, p := range ptrs {
		if p != nil {
			return cloneU64Ptr(p)
		}
	}
	return nil
}
