package rewind

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Need int

const (
	NeedAppend Need = iota
	NeedAlreadyThere
	NeedObsolete
)

var ErrAnchorWouldBlock = errors.New("transcript kept growing while the rewind point was being written")

type anchorRow struct {
	kind           *string
	uuid           *string
	parent         *string
	sidechain      bool
	meta           bool
	compactSummary bool
	leafPresent    bool
	leaf           *string
	explicit       bool
	message        map[string]json.RawMessage
	messageObject  bool
}

func decodeAnchorRow(line string) (anchorRow, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil || raw == nil {
		return anchorRow{}, false
	}
	var r anchorRow
	var ok bool
	if r.kind, ok = optString(raw, "type"); !ok {
		return anchorRow{}, false
	}
	if r.uuid, ok = optString(raw, "uuid"); !ok {
		return anchorRow{}, false
	}
	if r.parent, ok = optString(raw, "parentUuid"); !ok {
		return anchorRow{}, false
	}
	if r.sidechain, ok = optBool(raw, "isSidechain"); !ok {
		return anchorRow{}, false
	}
	if r.meta, ok = optBool(raw, "isMeta"); !ok {
		return anchorRow{}, false
	}
	if r.compactSummary, ok = optBool(raw, "isCompactSummary"); !ok {
		return anchorRow{}, false
	}
	if v, present := raw["leafUuid"]; present {
		r.leafPresent = true
		if !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return anchorRow{}, false
			}
			r.leaf = &s
		}
	}
	if r.explicit, ok = optBool(raw, "explicit"); !ok {
		return anchorRow{}, false
	}
	if m, present := raw["message"]; present && !bytes.Equal(bytes.TrimSpace(m), []byte("null")) {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(m, &obj); err == nil && obj != nil {
			r.message = obj
			r.messageObject = true
		}
	}
	return r, true
}

func optString(raw map[string]json.RawMessage, key string) (*string, bool) {
	v, present := raw[key]
	if !present || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return nil, true
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return nil, false
	}
	return &s, true
}

func optBool(raw map[string]json.RawMessage, key string) (bool, bool) {
	v, present := raw[key]
	if !present {
		return false, true
	}
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		return false, false
	}
	return b, true
}

func anchorRows(jsonl string) []anchorRow {
	var out []anchorRow
	for _, l := range strings.Split(jsonl, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if r, ok := decodeAnchorRow(l); ok {
			out = append(out, r)
		}
	}
	return out
}

func (r anchorRow) isKind(k string) bool {
	return r.kind != nil && *r.kind == k
}

func (r anchorRow) isTurnRow() bool {
	return (r.isKind("user") || r.isKind("assistant")) && !r.sidechain
}

func (r anchorRow) promptText() (string, bool) {
	if !r.isKind("user") || r.meta || r.compactSummary || r.sidechain || !r.messageObject {
		return "", false
	}
	rawContent, ok := r.message["content"]
	if !ok {
		return "", false
	}
	var text string
	var asString string
	if err := json.Unmarshal(rawContent, &asString); err == nil {
		text = asString
	} else {
		var elems []json.RawMessage
		if err := json.Unmarshal(rawContent, &elems); err != nil {
			return "", false
		}
		blocks := make([]map[string]json.RawMessage, len(elems))
		for i, e := range elems {
			var b map[string]json.RawMessage
			if json.Unmarshal(e, &b) == nil {
				blocks[i] = b
			}
		}
		for _, b := range blocks {
			if blockType, _ := optString(b, "type"); blockType != nil && *blockType == "tool_result" {
				return "", false
			}
		}
		var parts []string
		for _, b := range blocks {
			if t, _ := optString(b, "text"); t != nil {
				parts = append(parts, *t)
			}
		}
		text = strings.Join(parts, "\n")
	}
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	return pastedcontent.Original(text), true
}

type anchorNode struct {
	parent *string
	text   *string
}

func AnchorFind(jsonl, target string, skip int) (*string, bool) {
	nodes := map[string]anchorNode{}
	var leaf *string
	for _, r := range anchorRows(jsonl) {
		if r.isKind("last-prompt") {
			switch {
			case r.leafPresent && r.leaf != nil:
				leaf = r.leaf
			case r.leafPresent && r.explicit:
				leaf = nil
			}
			continue
		}
		if r.uuid == nil {
			continue
		}
		if r.isTurnRow() {
			u := *r.uuid
			leaf = &u
		}
		var text *string
		if t, ok := r.promptText(); ok {
			text = &t
		}
		nodes[*r.uuid] = anchorNode{parent: r.parent, text: text}
	}
	want := Squash(target)
	remaining := skip
	cur := leaf
	steps := 0
	for cur != nil {
		steps++
		if steps > len(nodes)+1 {
			return nil, false
		}
		node, ok := nodes[*cur]
		if !ok {
			return nil, false
		}
		if node.text != nil && SameFirstLine(*node.text, target) {
			if remaining == 0 {
				if Squash(*node.text) == want {
					return node.parent, true
				}
				return nil, false
			}
			remaining--
		}
		cur = node.parent
	}
	return nil, false
}

func AnchorLine(sessionID string, leaf *string) string {
	var leafVal any
	if leaf != nil {
		leafVal = *leaf
	}
	b, err := serdejson.MarshalSorted(map[string]any{
		"type":      "last-prompt",
		"leafUuid":  leafVal,
		"explicit":  true,
		"rewound":   true,
		"sessionId": sessionID,
	})
	if err != nil {
		return ""
	}
	return string(b)
}

func AnchorNeed(tail string, leaf *string) Need {
	lastIsAnchor := false
	for _, r := range anchorRows(tail) {
		if r.isTurnRow() {
			return NeedObsolete
		}
		if r.isKind("last-prompt") && r.leafPresent {
			lastIsAnchor = r.explicit && sameLeaf(r.leaf, leaf)
		}
	}
	if lastIsAnchor {
		return NeedAlreadyThere
	}
	return NeedAppend
}

func sameLeaf(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func AnchorRecord(ctx context.Context, store *db.CoreStore, bot db.Bot, run db.Run, text string, skip int) {
	if run.NativeSessionID == nil || run.TranscriptPath == nil {
		slog.Warn("rewind: the run has no session/transcript on record; the next resume may bring the rewound turns back", "bot", bot.Name)
		return
	}
	sid, path := *run.NativeSessionID, *run.TranscriptPath
	var host string
	if err := store.Read(func(q db.CoreConn) error {
		h, err := db.BotHost(ctx, q, bot.ID)
		host = h
		return err
	}); err != nil {
		slog.Warn("rewind: could not tell the bot's host; the rewind point is not pinned", "bot", bot.Name, "error", err)
		return
	}
	if host != db.LocalHost {
		slog.Info("rewind: remote bot; the rewind point is not pinned for the next resume", "bot", bot.Name)
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("rewind: could not read the transcript; the rewind point is not pinned", "bot", bot.Name, "transcript", path, "error", err)
		return
	}
	leaf, found := AnchorFind(string(b), text, skip)
	if !found {
		slog.Warn("rewind: the rewound prompt was not found in the transcript; the next resume may bring the rewound turns back", "bot", bot.Name, "session", sid)
		return
	}
	n := int64(len(b))
	err = store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO rewind_anchors (session_id, bot_id, transcript_path, leaf_uuid, transcript_len, created_at) VALUES (?,?,?,?,?,?)
         ON CONFLICT(session_id) DO UPDATE SET bot_id=excluded.bot_id, transcript_path=excluded.transcript_path,
           leaf_uuid=excluded.leaf_uuid, transcript_len=excluded.transcript_len, created_at=excluded.created_at`,
			sid, bot.ID, path, nullableString(leaf), n, db.Now())
		return err
	})
	if err != nil {
		slog.Warn("rewind: could not record the rewind point", "bot", bot.Name, "error", err)
		return
	}
	slog.Info("rewind: pinned the rewind point for the next resume", "bot", bot.Name, "session", sid)
}

func nullableString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func AnchorEnsure(ctx context.Context, store *db.CoreStore, sessionID string) {
	var path string
	var leaf *string
	var n int64
	found := false
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT transcript_path, leaf_uuid, transcript_len FROM rewind_anchors WHERE session_id = ?", sessionID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(db.StrictDests(&path, &leaf, &n)...)
	})
	if err != nil {
		slog.Warn("rewind: could not read the pinned rewind point", "session", sessionID, "error", err)
		return
	}
	if !found {
		return
	}
	if n < 0 {
		n = 0
	}
	verdict, err := AnchorApply(path, sessionID, leaf, uint64(n))
	switch {
	case err != nil:
		slog.Warn("rewind: could not write the rewind point; resuming may bring the rewound turns back", "session", sessionID, "error", err)
	case verdict == NeedAppend:
		slog.Info("rewind: wrote the rewind point into the transcript before resuming", "session", sessionID)
	case verdict == NeedObsolete:
		_ = store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "DELETE FROM rewind_anchors WHERE session_id = ?", sessionID)
			return err
		})
	}
}

func AnchorApply(path, sessionID string, leaf *string, length uint64) (Need, error) {
	f, err := openAnchorFile(path)
	if err != nil {
		return NeedObsolete, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return NeedObsolete, err
	}
	if !st.Mode().IsRegular() {
		return NeedObsolete, nil
	}
	return anchorDecideAndAppend(f, path, sessionID, leaf, length, func() {})
}

func anchorDecideAndAppend(f *os.File, path, sessionID string, leaf *string, length uint64, beforeAppend func()) (Need, error) {
	for attempt := 0; attempt < 3; attempt++ {
		st, err := f.Stat()
		if err != nil {
			return NeedObsolete, err
		}
		end := uint64(st.Size())
		if end < length {
			return NeedObsolete, nil
		}
		tail := make([]byte, end-length)
		if _, err := f.ReadAt(tail, int64(length)); err != nil && !(err == io.EOF && len(tail) == 0) {
			return NeedObsolete, err
		}
		verdict := AnchorNeed(string(tail), leaf)
		if verdict != NeedAppend {
			return verdict, nil
		}
		beforeAppend()
		meta, err := f.Stat()
		if err != nil {
			return NeedObsolete, err
		}
		if uint64(meta.Size()) != end {
			continue
		}
		lst, err := os.Lstat(path)
		if err != nil || !os.SameFile(meta, lst) {
			return NeedObsolete, nil
		}
		sep := ""
		if end > 0 {
			last := make([]byte, 1)
			if _, err := f.ReadAt(last, int64(end-1)); err == nil && last[0] != '\n' {
				sep = "\n"
			}
		}
		if _, err := f.Write([]byte(sep + AnchorLine(sessionID, leaf) + "\n")); err != nil {
			return NeedObsolete, err
		}
		return NeedAppend, nil
	}
	return NeedObsolete, ErrAnchorWouldBlock
}
