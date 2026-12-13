package httpx

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSerdeJSONWritesTheBodyWithoutATrailingNewline(t *testing.T) {
	rec := httptest.NewRecorder()
	SerdeJSON(rec, http.StatusCreated, map[string]any{"a": "<b>"}, "test")
	if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Body.String(); got != `{"a":"<b>"}` {
		t.Fatalf("body %q", got)
	}
}

func TestSerdeJSONAnswers500WithoutABodyWhenItCannotEncode(t *testing.T) {
	rec := httptest.NewRecorder()
	SerdeJSON(rec, http.StatusOK, make(chan int), "test")
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("got %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestEncodeJSONKeepsHTMLAndDropsTheEncoderNewline(t *testing.T) {
	rec := httptest.NewRecorder()
	EncodeJSON(rec, http.StatusAccepted, map[string]string{"a": "<b>&"})
	if rec.Code != http.StatusAccepted || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Body.String(); got != `{"a":"<b>&"}` {
		t.Fatalf("body %q", got)
	}
}

func TestEncodeJSONAnswers500AsPlainTextWhenItCannotEncode(t *testing.T) {
	rec := httptest.NewRecorder()
	EncodeJSON(rec, http.StatusOK, math.NaN())
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("got %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestSortedJSONSortsKeys(t *testing.T) {
	rec := httptest.NewRecorder()
	SortedJSON(rec, http.StatusOK, map[string]any{"b": 1, "a": map[string]any{"d": 2, "c": "<x>"}}, "test")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Body.String(); got != `{"a":{"c":"<x>","d":2},"b":1}` {
		t.Fatalf("body %q", got)
	}
}

func TestSortedJSONAnswers500WithoutABodyWhenItCannotEncode(t *testing.T) {
	rec := httptest.NewRecorder()
	SortedJSON(rec, http.StatusOK, make(chan int), "test")
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("got %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}
