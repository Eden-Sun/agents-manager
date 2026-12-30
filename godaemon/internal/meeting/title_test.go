package meeting

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestLiveTitleStaysInMemory(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	synctest.Test(t, func(t *testing.T) {
		s, f, _ := noticed(t, nil)
		const title = "private title 731"
		unsaved := func() {
			t.Helper()
			files, err := os.ReadDir(s.cfg.Dir)
			if err != nil || len(files) == 0 {
				t.Fatal("no state to inspect", err)
			}
			for _, file := range files {
				raw, err := os.ReadFile(filepath.Join(s.cfg.Dir, file.Name()))
				if err != nil || strings.Contains(string(raw), title) {
					t.Fatal("title saved in", file.Name(), err)
				}
			}
			if strings.Contains(logs.String(), title) {
				t.Fatal("title logged")
			}
		}
		guest := true
		if _, err := s.replaceUpcoming(t.Context(), "bot", []appointment{{ID: "m", Title: title, Start: time.Now(), End: time.Now().Add(time.Hour), Guest: &guest}}); err != nil {
			t.Fatal(err)
		}
		toggleApproval(t, s)
		got, err := s.start(t.Context(), "bot", testLink, marker, "m", "")
		if err != nil || got.Title != title {
			t.Fatal(got.Title, err)
		}
		advance(10 * time.Second)
		if live := s.Current(); !live.Ready || live.Title != title {
			t.Fatal(live)
		}
		for _, event := range f.events {
			if strings.Contains(event, title) != strings.HasPrefix(event, "meeting{") {
				t.Fatal(event)
			}
		}
		unsaved()
		restarted, err := New(t.Context(), s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if restarted.Current() != nil {
			t.Fatal("title survived a restart")
		}
		synctest.Wait()
		if err := restarted.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		unsaved()
	})
}

func TestManualJoinHasNoTitle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := setup(t)
		got, err := s.Start(t.Context(), "bot", testLink, marker)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(got)
		if err != nil || strings.Contains(string(data), `"title"`) {
			t.Fatal(string(data), err)
		}
		s.Leave()
		synctest.Wait()
	})
}
