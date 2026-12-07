package c1

import (
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func getTranslateRecord(w http.ResponseWriter, r *http.Request) {
	st := deps.Current()
	id := r.PathValue("id")
	var content, botID, projectID string
	err := st.DB.QueryRowContext(r.Context(),
		"SELECT m.content, c.bot_id, b.project_id FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN bots b ON b.id = c.bot_id WHERE m.id = ?",
		id,
	).Scan(&content, &botID, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		notFound(w, "message")
		return
	}
	if err != nil {
		deps.Proxy(w, r)
		return
	}
	path := msgtranslate.CachePath(st.DataDir, msgtranslate.CacheKey(id, content))
	var record *msgtranslate.Record
	if e, ok := msgtranslate.LoadEntry(path); ok {
		if rec, ok := msgtranslate.RecordFromEntry(e, path, &msgtranslate.MessageContext{ID: id, BotID: botID, ProjectID: projectID, Content: content}); ok {
			record = &rec
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"message_id": id, "record": record})
}

func listTranslateRecords(w http.ResponseWriter, r *http.Request) {
	st := deps.Current()
	q := r.URL.Query()

	limit := uint64(50)
	if q.Has("limit") {
		n, err := strconv.ParseUint(q.Get("limit"), 10, 64)
		if err != nil {
			deps.Proxy(w, r)
			return
		}
		limit = n
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	var projectID, before, filter *string
	if q.Has("project_id") {
		v := q.Get("project_id")
		projectID = &v
	}
	if q.Has("before") {
		v := q.Get("before")
		before = &v
	}
	if q.Has("filter") {
		v := q.Get("filter")
		filter = &v
	}

	all := msgtranslate.CollectRecords(filepath.Join(st.DataDir, msgtranslate.CacheDir))
	kept := make([]msgtranslate.Record, 0, len(all))
	for _, rec := range all {
		if projectID != nil && (rec.ProjectID == nil || *rec.ProjectID != *projectID) {
			continue
		}
		if before != nil && triageledger.CmpTS(rec.At, *before) >= 0 {
			continue
		}
		if !filterKeeps(filter, rec) {
			continue
		}
		kept = append(kept, rec)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		return triageledger.CmpTS(kept[j].At, kept[i].At) < 0
	})

	hasMore := uint64(len(kept)) > limit
	if hasMore {
		kept = kept[:limit]
	}
	var nextBefore *string
	if hasMore && len(kept) > 0 {
		at := kept[len(kept)-1].At
		nextBefore = &at
	}
	for i := range kept {
		for j := range kept[i].Attempts {
			kept[i].Attempts[j].Text = nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": kept, "next_before": nextBefore})
}

func filterKeeps(filter *string, rec msgtranslate.Record) bool {
	if filter == nil {
		return true
	}
	switch *filter {
	case "retried":
		return rec.Retried
	case "failed":
		return rec.CheckFailed
	case "rejected":
		return rec.Status == "rejected"
	}
	return true
}
