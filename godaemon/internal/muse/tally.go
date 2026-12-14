package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
)

type TallyDeps struct {
	ListFiles func(ctx context.Context) ([]string, error)
	Size      func(ctx context.Context, path string) (int64, error)
	ReadSince func(ctx context.Context, path string, offset int64, maxBytes int) ([]byte, error)
	Load      func() ([]byte, error)
	Save      func(data []byte) error
}

type tallyFile struct {
	Offset int64      `json:"offset"`
	Usage  TokenUsage `json:"usage"`
}

type tallyState struct {
	Files map[string]*tallyFile `json:"files"`
}

type UsageTally struct {
	deps   TallyDeps
	mu     sync.Mutex
	loaded bool
	state  tallyState
}

func NewUsageTally(deps TallyDeps) *UsageTally {
	return &UsageTally{deps: deps, state: tallyState{Files: map[string]*tallyFile{}}}
}

type usageEntry struct {
	Usage *struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
	} `json:"usage"`
	Message *struct {
		Usage *struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

func scanUsageChunk(buf []byte) (TokenUsage, int64) {
	var total TokenUsage
	consumed := int64(0)
	for len(buf) > 0 {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(buf[:i])
		consumed += int64(i + 1)
		buf = buf[i+1:]
		if len(line) == 0 {
			continue
		}
		var e usageEntry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		u := e.Usage
		if u == nil && e.Message != nil {
			u = e.Message.Usage
		}
		if u == nil {
			continue
		}
		total = total.Add(TokenUsage{
			Input:         u.InputTokens,
			CacheCreation: u.CacheCreationInputTokens,
			CacheRead:     u.CacheReadInputTokens,
			Output:        u.OutputTokens,
		})
	}
	return total, consumed
}

func (t *UsageTally) ensureLoaded() {
	if t.loaded {
		return
	}
	t.loaded = true
	if t.deps.Load == nil {
		return
	}
	data, err := t.deps.Load()
	if err != nil || len(data) == 0 {
		return
	}
	var s tallyState
	if json.Unmarshal(data, &s) == nil && s.Files != nil {
		t.state = s
	}
}

func (t *UsageTally) Refresh(ctx context.Context) (TokenUsage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureLoaded()
	paths, err := t.deps.ListFiles(ctx)
	if err != nil {
		return TokenUsage{}, err
	}
	changed := false
	for _, path := range paths {
		f := t.state.Files[path]
		if f == nil {
			f = &tallyFile{}
			t.state.Files[path] = f
		}
		size, err := t.deps.Size(ctx, path)
		if err != nil {
			continue
		}
		if size < f.Offset {
			f.Offset = 0
			f.Usage = TokenUsage{}
			changed = true
		}
		if size == f.Offset {
			continue
		}
		maxBytes := 1 << 20
		for f.Offset < size {
			buf, err := t.deps.ReadSince(ctx, path, f.Offset, maxBytes)
			if err != nil || len(buf) == 0 {
				break
			}
			used, consumed := scanUsageChunk(buf)
			if consumed == 0 {
				if f.Offset+int64(len(buf)) >= size {
					break
				}
				if maxBytes < 64<<20 {
					maxBytes *= 4
					continue
				}
				f.Offset += int64(len(buf))
				continue
			}
			f.Usage = f.Usage.Add(used)
			f.Offset += consumed
			changed = true
		}
	}
	if changed && t.deps.Save != nil {
		if data, err := json.Marshal(t.state); err == nil {
			_ = t.deps.Save(data)
		}
	}
	var total TokenUsage
	for _, f := range t.state.Files {
		total = total.Add(f.Usage)
	}
	return total, nil
}
