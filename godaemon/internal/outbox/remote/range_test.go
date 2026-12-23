//go:build unix

package remote

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

func rangeData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + (i*7+i/251)%26)
	}
	return b
}

func shellStream(env ...string) func(string) (io.ReadCloser, error) {
	return func(script string) (io.ReadCloser, error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		if len(env) > 0 {
			cmd.Env = append(os.Environ(), env...)
		}
		out, _ := cmd.Output()
		return io.NopCloser(bytes.NewReader(out)), nil
	}
}

func rangeTarget(t *testing.T, size int, stream func(string) (io.ReadCloser, error)) (*Target, *fakeConn, []byte, string) {
	t.Helper()
	_, d := box(t)
	data := rangeData(size)
	must(t, os.WriteFile(filepath.Join(d, "clip.mp4"), data, 0o600))
	conn := &fakeConn{name: "mac"}
	conn.connected.Store(true)
	conn.stream = stream
	return &Target{Conn: conn, Dir: physical(t, d)}, conn, data, d
}

var rangeHeaders = []string{
	"bytes=0-", "bytes=0-0", "bytes=0-1", "bytes=10-20", "bytes=60-70", "bytes=63-63", "bytes=64-64", "bytes=64-",
	"bytes=65535-65700", "bytes=65599-65601", "bytes=65600-", "bytes=131136-131200", "bytes=131072-", "bytes=199999-",
	"bytes=-1", "bytes=-64", "bytes=-65", "bytes=-100", "bytes=-199999", "bytes=-200000", "bytes=-300000",
	"bytes=5-999999999", "bytes=0-99999999999", "bytes=200000-", "bytes=99999999999-", "bytes=-0",
}

func checkRanges(t *testing.T, size int, stream func(string) (io.ReadCloser, error)) {
	t.Helper()
	tg, _, data, _ := rangeTarget(t, size, stream)
	for _, header := range rangeHeaders {
		spec, ok := outbox.ParseRangeSpec(header)
		if !ok {
			t.Fatalf("%s did not parse", header)
		}
		start, length, kind := spec.Resolve(int64(size))
		d, err := FileRange(context.Background(), tg, "clip.mp4", true, spec, "")
		if err != nil {
			t.Fatalf("size %d %s: %v", size, header, err)
		}
		rec := httptest.NewRecorder()
		if err := d.Write(rec); err != nil {
			t.Fatalf("size %d %s: write %v", size, header, err)
		}
		if kind == outbox.RangeUnsatisfiable {
			if rec.Code != http.StatusRequestedRangeNotSatisfiable || rec.Body.Len() != 0 || rec.Header().Get("Content-Range") != "bytes */"+strconv.Itoa(size) {
				t.Fatalf("size %d %s: code=%d headers=%v", size, header, rec.Code, rec.Header())
			}
			continue
		}
		want := data[start : start+length]
		wantRange := "bytes " + strconv.FormatInt(start, 10) + "-" + strconv.FormatInt(start+length-1, 10) + "/" + strconv.Itoa(size)
		if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), want) || rec.Header().Get("Content-Range") != wantRange {
			t.Fatalf("size %d %s: code=%d got %d bytes want %d, Content-Range=%q want %q", size, header, rec.Code, rec.Body.Len(), len(want), rec.Header().Get("Content-Range"), wantRange)
		}
		if rec.Header().Get("Content-Length") != strconv.FormatInt(length, 10) || rec.Header().Get("Accept-Ranges") != "bytes" || rec.Header().Get("Last-Modified") == "" {
			t.Fatalf("size %d %s: headers=%v", size, header, rec.Header())
		}
		if rec.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
			t.Fatalf("size %d %s: headers=%v", size, header, rec.Header())
		}
	}
}

func TestRemoteRangeReturnsExactlyTheRequestedSlice(t *testing.T) {
	for _, size := range []int{200000, 100, 64, 65, 1} {
		checkRanges(t, size, shellStream())
	}
}

func TestRemoteRangeWithBusyboxTools(t *testing.T) {
	busybox, err := exec.LookPath("busybox")
	if err != nil {
		t.Skip("busybox is not installed")
	}
	bin := t.TempDir()
	for _, tool := range []string{"dd", "tail", "head"} {
		must(t, os.Symlink(busybox, filepath.Join(bin, tool)))
	}
	for _, size := range []int{200000, 100} {
		checkRanges(t, size, shellStream("PATH="+bin+":"+os.Getenv("PATH")))
	}
}

func TestRemoteRangeOfAnEmptyFileIsUnsatisfiable(t *testing.T) {
	tg, _, _, _ := rangeTarget(t, 0, shellStream())
	spec, _ := outbox.ParseRangeSpec("bytes=0-")
	d, err := FileRange(context.Background(), tg, "clip.mp4", true, spec, "")
	if err != nil || !d.Unsatisfiable || d.Size != 0 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestRemoteRangeKeepsEveryPathCheck(t *testing.T) {
	base, d := box(t)
	must(t, os.WriteFile(filepath.Join(d, "report.txt"), []byte("hello"), 0o600))
	must(t, os.Symlink(filepath.Join(base, "secret.txt"), filepath.Join(d, "link.txt")))
	must(t, os.Link(filepath.Join(d, "report.txt"), filepath.Join(d, "twin.txt")))
	must(t, os.Mkdir(filepath.Join(d, "sub"), 0o700))
	spec, _ := outbox.ParseRangeSpec("bytes=0-1")
	for _, bad := range []string{"link.txt", "sub", "missing.txt", "report.txt", "twin.txt"} {
		if out := strings.TrimSpace(shOut(t, RangeScript(physical(t, d), bad, spec))); out != "AM_OUTBOX_MISSING" {
			t.Fatalf("%s: %q", bad, out)
		}
	}
	must(t, os.Remove(filepath.Join(d, "twin.txt")))
	if out := shOut(t, RangeScript(physical(t, d), "report.txt", spec)); !strings.HasPrefix(out, "AM_OUTBOX_RANGE 5 ") || !strings.HasSuffix(out, " 0 2\nhello") {
		t.Fatalf("%q", out)
	}
	big := filepath.Join(d, "big.bin")
	f, err := os.Create(big)
	must(t, err)
	must(t, f.Truncate(outbox.MaxBytes+1))
	must(t, f.Close())
	if out := strings.TrimSpace(shOut(t, RangeScript(physical(t, d), "big.bin", spec))); out != "AM_OUTBOX_TOO_LARGE "+strconv.FormatInt(outbox.MaxBytes+1, 10) {
		t.Fatalf("%q", out)
	}
}

func TestRemoteRangeOfAFileThatShrankAfterTheProbeFailsInsteadOfPadding(t *testing.T) {
	base, d := box(t)
	path := filepath.Join(d, "clip.mp4")
	short := filepath.Join(base, "short")
	spec, _ := outbox.ParseRangeSpec("bytes=1000-150000")
	for _, left := range []int{0, 30, 2000, 100000} {
		must(t, os.WriteFile(path, rangeData(200000), 0o600))
		must(t, os.WriteFile(short, rangeData(left), 0o600))
		shrink := "cat '" + short + "' > '" + path + "'"
		conn := &fakeConn{name: "mac"}
		conn.connected.Store(true)
		conn.stream = func(string) (io.ReadCloser, error) {
			out, _ := exec.Command("/bin/sh", "-c", RangeScriptRace(physical(t, d), "clip.mp4", spec, shrink, defaultLsof)).Output()
			return io.NopCloser(bytes.NewReader(out)), nil
		}
		got, err := FileRange(context.Background(), &Target{Conn: conn, Dir: physical(t, d)}, "clip.mp4", true, spec, "")
		if err != nil {
			continue
		}
		rec := httptest.NewRecorder()
		if err := got.Write(rec); err == nil {
			t.Fatalf("left %d: a short slice was served as complete: %d bytes", left, rec.Body.Len())
		}
		if rec.Body.Len() >= 149001 {
			t.Fatalf("left %d: %d bytes", left, rec.Body.Len())
		}
	}
}

func TestRemoteRangeFallsBackToTheWholeFile(t *testing.T) {
	spec, _ := outbox.ParseRangeSpec("bytes=1-2")
	whole := func(t *testing.T, tg *Target, ifRange string) {
		t.Helper()
		d, err := FileRange(context.Background(), tg, "clip.mp4", true, spec, ifRange)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err := d.Write(rec); err != nil || rec.Code != http.StatusOK || rec.Body.String() != "hello" || rec.Header().Get("Content-Range") != "" {
			t.Fatalf("code=%d body=%q err=%v headers=%v", rec.Code, rec.Body.String(), err, rec.Header())
		}
	}
	for name, first := range map[string]string{
		"an old script answers with the whole file":  "AM_OUTBOX_FILE 5\nhello",
		"the range line is not understood":           "AM_OUTBOX_RANGE 5 x 1 2\nhello",
		"the slice disagrees with the request":       "AM_OUTBOX_RANGE 5 1700000000 0 2\nhellohe",
		"the slice leaves the file":                  "AM_OUTBOX_RANGE 5 1700000000 4 2\nhello",
		"an unsatisfiable answer to a valid request": "AM_OUTBOX_RANGE 5 1700000000 0 0\nhello",
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			conn := &fakeConn{name: "mac"}
			conn.connected.Store(true)
			conn.stream = func(string) (io.ReadCloser, error) {
				calls++
				if calls == 1 {
					return io.NopCloser(strings.NewReader(first)), nil
				}
				return io.NopCloser(strings.NewReader("AM_OUTBOX_FILE 5\nhello")), nil
			}
			whole(t, &Target{Conn: conn, Dir: "/srv/outbox"}, "")
		})
	}
	tg, _, _, d := rangeTarget(t, 5, shellStream())
	must(t, os.WriteFile(filepath.Join(d, "clip.mp4"), []byte("hello"), 0o600))
	whole(t, tg, "Mon, 02 Jan 2006 15:04:05 GMT")
	whole(t, tg, `"etag"`)
	fi, err := os.Stat(filepath.Join(d, "clip.mp4"))
	must(t, err)
	got, err := FileRange(context.Background(), tg, "clip.mp4", true, spec, fi.ModTime().UTC().Format(http.TimeFormat))
	if err != nil || !got.Partial || got.Start != 1 || got.Len != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	got.Body.Close()
}
