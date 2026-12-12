package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type uploadReader func([]byte) (int, error)

func (f uploadReader) Read(p []byte) (int, error) { return f(p) }

func b9Upload(ctx context.Context, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/bots/b1/attachments?name=x.txt", body)
	r.Header = userHeaders()
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestUploadSlotsAreTakenBeforeReadingAndReleasedAfterReadFailure(t *testing.T) {
	g := newAttachRig(t)
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	old := uploadSlots
	uploadSlots = make(chan struct{}, cap(old))
	t.Cleanup(func() { uploadSlots = old })
	type held struct {
		cancel context.CancelFunc
		done   chan *httptest.ResponseRecorder
	}
	var holds []held
	defer func() {
		for _, h := range holds {
			h.cancel()
			<-h.done
		}
	}()
	for range UploadConcurrency {
		ctx, cancel := context.WithCancel(deadline)
		started := make(chan struct{})
		done := make(chan *httptest.ResponseRecorder, 1)
		holds = append(holds, held{cancel, done})
		go func() {
			done <- b9Upload(ctx, uploadReader(func([]byte) (int, error) {
				close(started)
				<-ctx.Done()
				return 0, errors.New("upload interrupted")
			}))
		}()
		select {
		case <-started:
		case <-deadline.Done():
			t.Fatal(deadline.Err())
		}
	}
	read := 0
	w := b9Upload(t.Context(), uploadReader(func([]byte) (int, error) { read++; return 0, io.EOF }))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || read != 0 || g.count() != 0 {
		t.Errorf("full upload: status=%d body reads=%d rows=%d", w.Code, read, g.count())
	}
	holds[0].cancel()
	if w := <-holds[0].done; w.Code != http.StatusBadRequest {
		t.Errorf("interrupted upload: %d %s", w.Code, w.Body)
	}
	holds = holds[1:]
	w = b9Upload(t.Context(), strings.NewReader("data"))
	if w.Code != http.StatusOK || g.count() != 1 {
		t.Fatalf("released upload slot: status=%d rows=%d body=%s", w.Code, g.count(), w.Body)
	}
}

type stagingUpload struct {
	ShadowAttachments
	writes []AttachmentWrite
	check  func(AttachmentWrite)
}

func (s *stagingUpload) Write(ctx context.Context, w AttachmentWrite) error {
	s.writes = append(s.writes, w)
	s.check(w)
	return s.ShadowAttachments.Write(ctx, w)
}

func TestTheAttachmentRowIsStagingWhenTheFileIsWritten(t *testing.T) {
	g := newAttachRig(t)
	var id string
	p := &stagingUpload{ShadowAttachments: g.e.rt.Attach.(ShadowAttachments)}
	p.check = func(w AttachmentWrite) {
		var state string
		err := g.e.conn.QueryRow("SELECT id,state FROM attachments WHERE agent_path=?", w.AgentPath).Scan(&id, &state)
		if err != nil || state != "staging" || string(w.Data) != "data" || w.ProjectDir != g.proj || w.Host != "local" || !w.Local {
			t.Errorf("row at write: id=%q state=%q error=%v file=%+v", id, state, err, w)
		}
	}
	g.e.rt.Attach = p
	a := decodeAttachment(t, b9Upload(t.Context(), strings.NewReader("data")))
	if len(p.writes) != 1 || a["id"] != id || g.row(a["id"].(string))["state"] != "ready" {
		t.Fatalf("attachment=%v writes=%d staged id=%s", a, len(p.writes), id)
	}
}

func TestUploadRefusesAProjectMetadataSymlinkOrARealMetadataFile(t *testing.T) {
	for _, mode := range []string{"shadow_symlink", "real_symlink", "real_file"} {
		t.Run(mode, func(t *testing.T) {
			g := newAttachRig(t)
			base, elsewhere := g.proj, t.TempDir()
			if mode == "shadow_symlink" {
				base, elsewhere = filepath.Join(g.dir, "attachfs", g.proj), filepath.Join(g.dir, "elsewhere")
				if err := os.MkdirAll(elsewhere, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(base, 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(base, ".agents-manager")
			if mode == "real_file" {
				if err := os.WriteFile(file, []byte("unchanged"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				rel, err := filepath.Rel(base, elsewhere)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(rel, file); err != nil {
					t.Fatal(err)
				}
			}
			w := b9Upload(t.Context(), strings.NewReader("data"))
			var state string
			err := g.e.conn.QueryRow("SELECT state FROM attachments").Scan(&state)
			entries, readErr := os.ReadDir(elsewhere)
			if w.Code != http.StatusBadGateway || state != "failed" || err != nil || readErr != nil || len(entries) != 0 {
				t.Errorf("status=%d row=%q err=%v target=%v err=%v", w.Code, state, err, entries, readErr)
			}
			if mode == "real_file" {
				content, err := os.ReadFile(file)
				if string(content) != "unchanged" || err != nil {
					t.Errorf("metadata file=%q err=%v", content, err)
				}
			}
		})
	}
}
