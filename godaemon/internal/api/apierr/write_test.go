package apierr

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func openSQLite(t *testing.T, dir string) *sql.DB {
	dbConn, err := sql.Open("sqlite", "file:"+db.Path(dir))
	if err != nil {
		t.Fatalf("開啟 sqlite：%v", err)
	}
	return dbConn
}

func TestFromWriteBudgetReturnsUnavailableWithRetryAfter(t *testing.T) {
	got := FromWrite(db.ErrWriteTxBudget)
	if got.Status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", got.Status, http.StatusServiceUnavailable)
	}
	if got.RetryAfter != "1" {
		t.Fatalf("RetryAfter = %q, want %q", got.RetryAfter, "1")
	}
	if got.Body["error"] != "unavailable" || got.Body["reason"] != "db_busy" || got.Body["retryable"] != true {
		t.Fatalf("body = %v", got.Body)
	}
}

func TestFromWriteSQLiteBusyReturnsUnavailableWithRetryAfter(t *testing.T) {
	dir := t.TempDir()
	holder := openSQLite(t, dir)
	ctx := context.Background()
	if _, err := holder.ExecContext(ctx, "CREATE TABLE busy_t(id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("建立資料表：%v", err)
	}
	if _, err := holder.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		t.Fatalf("BEGIN EXCLUSIVE：%v", err)
	}
	contender := openSQLite(t, dir)
	_, err := contender.ExecContext(ctx, "INSERT INTO busy_t(id) VALUES (1)")
	if err == nil {
		t.Fatal("INSERT 在別人持有 exclusive 時竟然成功")
	}
	if db.SQLiteCode(err) != db.SQLiteBusy {
		t.Fatalf("sqlite code = %d, want %d", db.SQLiteCode(err), db.SQLiteBusy)
	}
	got := FromWrite(err)
	if got.Status != http.StatusServiceUnavailable || got.RetryAfter != "1" {
		t.Fatalf("status = %d, RetryAfter = %q", got.Status, got.RetryAfter)
	}
	if got.Body["error"] != "unavailable" || got.Body["reason"] != "db_busy" || got.Body["retryable"] != true {
		t.Fatalf("body = %v", got.Body)
	}
}

func TestFromWritePassesApiErrorThrough(t *testing.T) {
	own := &Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad", "message": "內容"}}
	got := FromWrite(own)
	if got != own {
		t.Fatalf("FromWrite 回傳 %v，want %v", got, own)
	}
	if got.Status != http.StatusBadRequest || got.Body["error"] != "bad" || got.Body["message"] != "內容" {
		t.Fatalf("原樣回傳的 Error 狀態與 body 跑掉了：%v", got)
	}
}

func TestFromWriteConstraintWithHandlerReturnsHandler(t *testing.T) {
	dir := t.TempDir()
	dbConn := openSQLite(t, dir)
	ctx := context.Background()
	if _, err := dbConn.ExecContext(ctx, "CREATE TABLE c_t(id INTEGER PRIMARY KEY, v TEXT UNIQUE)"); err != nil {
		t.Fatalf("建立資料表：%v", err)
	}
	if _, err := dbConn.ExecContext(ctx, "INSERT INTO c_t(id, v) VALUES (1, 'x')"); err != nil {
		t.Fatalf("第一次插入：%v", err)
	}
	_, err := dbConn.ExecContext(ctx, "INSERT INTO c_t(id, v) VALUES (1, 'x')")
	if db.SQLiteCode(err) != db.SQLiteConstraint {
		t.Fatalf("sqlite code = %d, want %d", db.SQLiteCode(err), db.SQLiteConstraint)
	}
	handler := &Error{Status: http.StatusConflict, Body: map[string]any{"error": "constraint", "message": "重複的 unique 值"}}
	got := FromWrite(err, handler)
	if got != handler {
		t.Fatalf("FromWrite 回傳 %v，want %v", got, handler)
	}
	if got.Status != http.StatusConflict || got.Body["error"] != "constraint" {
		t.Fatalf("onConstraint 的狀態與 body 跑掉了：%v", got)
	}
}

func TestFromWriteConstraintWithoutHandlerIsUpstream(t *testing.T) {
	dir := t.TempDir()
	dbConn := openSQLite(t, dir)
	ctx := context.Background()
	if _, err := dbConn.ExecContext(ctx, "CREATE TABLE c_t(id INTEGER PRIMARY KEY, v TEXT UNIQUE)"); err != nil {
		t.Fatalf("建立資料表：%v", err)
	}
	if _, err := dbConn.ExecContext(ctx, "INSERT INTO c_t(id, v) VALUES (1, 'x')"); err != nil {
		t.Fatalf("第一次插入：%v", err)
	}
	_, err := dbConn.ExecContext(ctx, "INSERT INTO c_t(id, v) VALUES (1, 'x')")
	if db.SQLiteCode(err) != db.SQLiteConstraint {
		t.Fatalf("sqlite code = %d, want %d", db.SQLiteCode(err), db.SQLiteConstraint)
	}
	got := FromWrite(err)
	if got.Status != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", got.Status, http.StatusBadGateway)
	}
	if got.Body["error"] != "upstream" || got.Body["message"] != err.Error() {
		t.Fatalf("body = %v", got.Body)
	}
}

func TestFromWriteOtherErrorIsUpstream(t *testing.T) {
	got := FromWrite(errors.New("普通錯誤"))
	if got.Status != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", got.Status, http.StatusBadGateway)
	}
	if got.Body["error"] != "upstream" || got.Body["message"] != "普通錯誤" {
		t.Fatalf("body = %v", got.Body)
	}
}

func TestUpstreamIsBadGateway(t *testing.T) {
	got := Upstream(errors.New("連線失敗"))
	if got.Status != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", got.Status, http.StatusBadGateway)
	}
	if got.Body["error"] != "upstream" || got.Body["message"] != "連線失敗" {
		t.Fatalf("body = %v", got.Body)
	}
}

func TestErrorWriteSetsStatusContentTypeAndRetryAfter(t *testing.T) {
	w := httptest.NewRecorder()
	e := &Error{Status: http.StatusServiceUnavailable, RetryAfter: "1", Body: map[string]any{"error": "unavailable", "reason": "db_busy", "retryable": true}}
	e.Write(w)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q, want %q", w.Header().Get("Content-Type"), "application/json")
	}
	if w.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want %q", w.Header().Get("Retry-After"), "1")
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("解碼 body：%v", err)
	}
	if body["error"] != "unavailable" || body["reason"] != "db_busy" || body["retryable"] != true {
		t.Fatalf("body = %v", body)
	}
}

func TestJSONWritesStatusContentTypeAndUnescapedBody(t *testing.T) {
	w := httptest.NewRecorder()
	JSON(w, http.StatusOK, map[string]any{"error": "upstream", "message": "含 < 的內容"})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q, want %q", w.Header().Get("Content-Type"), "application/json")
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("解碼 body：%v", err)
	}
	if body["error"] != "upstream" || body["message"] != "含 < 的內容" {
		t.Fatalf("body = %v", body)
	}
	if w.Body.String() != `{"error":"upstream","message":"含 < 的內容"}` {
		t.Fatalf("body 字串 = %q", w.Body.String())
	}
}

func TestSortedJSONSortsKeysAndFallsBackToUpstream(t *testing.T) {
	rec := httptest.NewRecorder()
	SortedJSON(rec, http.StatusCreated, map[string]any{"b": "<x>", "a": 1})
	if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" || rec.Body.String() != `{"a":1,"b":"<x>"}` {
		t.Fatalf("got %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = httptest.NewRecorder()
	SortedJSON(rec, http.StatusOK, make(chan int))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadGateway || body["error"] != "upstream" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}
