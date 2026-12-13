package c1

import (
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func getTranslateRecord(w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	st := deps.Current()
	id := r.PathValue("id")
	var content, botID, projectID string
	err := st.DB.QueryRowContext(r.Context(),
		"SELECT m.content, c.bot_id, b.project_id FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN bots b ON b.id = c.bot_id WHERE m.id = ?",
		id,
	).Scan(db.StrictDests(&content, &botID, &projectID)...)
	if errors.Is(err, sql.ErrNoRows) {
		notFound(w, "message")
		return
	}
	if err != nil {
		deps.Fail(w, r, err)
		return
	}
	path := msgtranslate.CachePath(st.DataDir, msgtranslate.CacheKey(id, content))
	var record *msgtranslate.Record
	if e, ok := msgtranslate.LoadEntry(path); ok {
		if rec, ok := msgtranslate.RecordFromEntry(e, path, &msgtranslate.MessageContext{ID: id, BotID: botID, ProjectID: projectID, Content: content}); ok {
			record = &rec
		}
	}
	writeTranslateRecordJSON(w, map[string]any{"message_id": id, "record": record})
}

func listTranslateRecords(w http.ResponseWriter, r *http.Request) {
	var projectID, before, filter *string
	var limitPtr *uint64
	if !axumbody.Query(w, r,
		axumjson.Option("project_id", &projectID),
		axumjson.OptionU64("limit", &limitPtr),
		axumjson.Option("before", &before),
		axumjson.Option("filter", &filter),
	) {
		return
	}
	st := deps.Current()

	limit := uint64(50)
	if limitPtr != nil {
		limit = *limitPtr
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	records := msgtranslate.Records(filepath.Join(st.DataDir, msgtranslate.CacheDir))
	kept := make([]msgtranslate.Record, 0, 2*limit)
	hasMore := false
	trim := func() {
		sort.SliceStable(kept, func(i, j int) bool {
			return triageledger.CmpTS(kept[j].At, kept[i].At) < 0
		})
		if uint64(len(kept)) > limit {
			hasMore = true
			clear(kept[limit:])
			kept = kept[:limit]
		}
	}
	bounded := true
scan:
	for rec := range records {
		if projectID != nil && (rec.ProjectID == nil || *rec.ProjectID != *projectID) {
			continue
		}
		if before != nil && triageledger.CmpTS(rec.At, *before) >= 0 {
			continue
		}
		if !filterKeeps(filter, rec) {
			continue
		}
		if bounded {
			if _, err := time.Parse(time.RFC3339Nano, rec.At); err != nil {
				bounded = false
				if hasMore {
					kept = kept[:0]
					hasMore = false
					goto scan
				}
			}
		}
		for j := range rec.Attempts {
			rec.Attempts[j].Text = nil
		}
		kept = append(kept, rec)
		if bounded && len(kept) == cap(kept) {
			trim()
		}
	}
	trim()
	var nextBefore *string
	if hasMore && len(kept) > 0 {
		at := kept[len(kept)-1].At
		nextBefore = &at
	}
	writeTranslateRecordJSON(w, map[string]any{"records": kept, "next_before": nextBefore})
}

func writeTranslateRecordJSON(w http.ResponseWriter, v any) {
	raw, err := serdejson.MarshalSorted(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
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
