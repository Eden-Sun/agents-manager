package pickapi

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

func (r *rig) propose(text string) (int, map[string]any) {
	r.t.Helper()
	return r.call(propose, http.MethodPost, "/x", fmt.Sprintf(`{"text":%q}`, text), "")
}

func TestProposeReturnsTheOrderAndTheEffectiveOne(t *testing.T) {
	r := newRig(t)
	r.model.reply = `{"order":["queue"],"not_understood":["快的先用"]}`
	code, out := r.propose("排隊少的先，快的先用")
	if code != http.StatusOK || fmt.Sprint(out["order"]) != "[queue]" ||
		fmt.Sprint(out["order_effective"]) != "[queue use state quota_pace prefer_model]" ||
		fmt.Sprint(out["not_understood"]) != "[快的先用]" || out["error"] != "" {
		t.Fatal(code, out)
	}
}

func TestProposeNotMappedReturnsEmptyAndTheCode(t *testing.T) {
	r := newRig(t)
	r.model.reply = `{"order":["bogus"],"not_understood":["看心情"]}`
	code, out := r.propose("看心情")
	if code != http.StatusOK || out["error"] != "not_mapped" || fmt.Sprint(out["order"]) != "[]" || fmt.Sprint(out["order_effective"]) != "[]" {
		t.Fatal(code, out)
	}
}

func TestProposeHelperErrorsKeepTheShape(t *testing.T) {
	r := newRig(t)
	r.model.err = &claudeapi.Error{Kind: claudeapi.KindDisabled}
	code, out := r.propose("快的先用")
	if code != http.StatusOK || out["error"] != "disabled" || fmt.Sprint(out["order"]) != "[]" {
		t.Fatal(code, out)
	}
}

func TestProposeSavesNothing(t *testing.T) {
	r := newRig(t)
	r.model.reply = `{"order":["queue","use"],"not_understood":[]}`
	if code, _ := r.propose("排隊少的先"); code != http.StatusOK {
		t.Fatal(code)
	}
	_, out := r.call(list, http.MethodGet, "/x", "", "")
	if fmt.Sprint(out["order"]) != "[]" || fmt.Sprint(out["rules"]) != "[]" {
		t.Fatal(out)
	}
}

func TestProposeRejectsBadLengths(t *testing.T) {
	r := newRig(t)
	r.model.reply = `{"order":["use"],"not_understood":[]}`
	for _, text := range []string{"", "   ", strings.Repeat("字", 501)} {
		if code, out := r.propose(text); code != http.StatusBadRequest {
			t.Fatal(len(text), code, out)
		}
	}
	if r.model.calls != 0 {
		t.Fatal("the model was called for a refused length")
	}
	if code, _ := r.propose(strings.Repeat("字", 500)); code != http.StatusOK {
		t.Fatal(code)
	}
}

func TestProposeDoesNotLogTheSentence(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	r := newRig(t)
	r.model.reply = `{"order":["use"],"not_understood":["撞見的句子ZZQ7"]}`
	r.propose("撞見的句子ZZQ7 快的先用")
	r.model.err = &claudeapi.Error{Kind: claudeapi.KindBudget}
	r.propose("撞見的句子ZZQ7 另一句")
	if strings.Contains(buf.String(), "ZZQ7") {
		t.Fatal("sentence reached the log:", buf.String())
	}
}
