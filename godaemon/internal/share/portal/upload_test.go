//go:build unix

package portal

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const permitWait = 30 * time.Second

func (e *env) upload(token, name, ctype string, data []byte) (*http.Response, map[string]any) {
	e.t.Helper()
	u := e.srv.URL + "/s/" + token + "/api/upload"
	if name != "" {
		u += "?name=" + url.QueryEscape(name)
	}
	r, err := client().Post(u, ctype, bytes.NewReader(data))
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(r.Body).Decode(&out)
	return r, out
}

func (e *env) partialUpload(path string) net.Conn {
	e.t.Helper()
	addr := strings.TrimPrefix(e.srv.URL, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		e.t.Fatal(err)
	}
	hdr := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/octet-stream\r\nContent-Length: 1048576\r\nConnection: close\r\n\r\n", path, addr)
	if _, err := io.WriteString(c, hdr); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = c.Close() })
	return c
}

func responseStatus(t *testing.T, c net.Conn) int {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := c.Read(b); err != nil {
			t.Fatalf("response should arrive without the declared body: %v", err)
		}
		line = append(line, b[0])
		if b[0] == '\n' {
			break
		}
	}
	var code int
	if _, err := fmt.Sscanf(string(line), "HTTP/1.1 %d", &code); err != nil {
		t.Fatalf("%q", line)
	}
	return code
}

func waitPermit(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(permitWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(time.Millisecond)
	}
}

func uploadEnv(t *testing.T, wait time.Duration) (*env, string, string) {
	e := newEnv(t)
	e.portal.uploadWait = wait
	id, token := e.shareBot("share-upload-tests", core.ProfileRestricted)
	return e, id, token
}

func inboxCount(t *testing.T, dir string) int {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(ents)
}

func TestAnInvalidTokenIsRejectedBeforeTheUploadBodyIsRead(t *testing.T) {
	e := newEnv(t)
	c := e.partialUpload("/s/not-a-token/api/upload?name=x.txt")
	if s := responseStatus(t, c); s != 404 {
		t.Fatal(s)
	}
}

func TestBothUploadPermitsAreHeldUntilTheBodyIsReadAndAThirdIsRejectedUnread(t *testing.T) {
	e, _, token := uploadEnv(t, 300*time.Millisecond)
	path := "/s/" + token + "/api/upload?name=x.txt"
	e.partialUpload(path)
	e.partialUpload(path)
	waitPermit(t, "first two slow bodies should hold both upload permits", func() bool { return e.portal.uploads.InUse() == UploadSlots })
	third := e.partialUpload(path)
	if s := responseStatus(t, third); s != 429 {
		t.Fatal(s)
	}
}

func TestACapacityRejectionDoesNotSpendTheUploadRateLimit(t *testing.T) {
	e, _, token := uploadEnv(t, 20*time.Millisecond)
	path := "/s/" + token + "/api/upload?name=x.txt"
	first, second := e.partialUpload(path), e.partialUpload(path)
	waitPermit(t, "two slow bodies should hold both upload permits", func() bool { return e.portal.uploads.InUse() == UploadSlots })
	for i := 0; i < UploadsPerMin; i++ {
		c := e.partialUpload(path)
		if s := responseStatus(t, c); s != 429 {
			t.Fatalf("attempt %d: %d", i, s)
		}
		_ = c.Close()
	}
	_ = first.Close()
	_ = second.Close()
	waitPermit(t, "closing the slow bodies should return an upload permit", func() bool { return e.portal.uploads.InUse() < UploadSlots })
	if r, out := e.upload(token, "note.txt", "application/octet-stream", []byte("hello")); r.StatusCode != 200 {
		t.Fatalf("concurrency rejections must not fill the per-share upload window: %d %v", r.StatusCode, out)
	}
}

func TestInvalidUploadsSpendTheUploadRateLimit(t *testing.T) {
	e, _, token := uploadEnv(t, 300*time.Millisecond)
	for i := 0; i < UploadsPerMin; i++ {
		if r, _ := e.upload(token, "not-a-png.png", "application/octet-stream", []byte("not a png")); r.StatusCode != 415 {
			t.Fatalf("attempt %d: %d", i, r.StatusCode)
		}
	}
	if r, _ := e.upload(token, "not-a-png.png", "application/octet-stream", []byte("not a png")); r.StatusCode != 429 {
		t.Fatalf("the attempt past UploadsPerMin must be charged: %d", r.StatusCode)
	}
}

type zipEntry struct {
	name string
	data []byte
}

func zipStored(entries []zipEntry) []byte {
	var out, central bytes.Buffer
	le16 := func(b *bytes.Buffer, v uint16) { _ = binary.Write(b, binary.LittleEndian, v) }
	le32 := func(b *bytes.Buffer, v uint32) { _ = binary.Write(b, binary.LittleEndian, v) }
	for _, e := range entries {
		offset := uint32(out.Len())
		crc := crc32.ChecksumIEEE(e.data)
		le32(&out, 0x04034b50)
		for _, v := range []uint16{20, 0, 0, 0, 0} {
			le16(&out, v)
		}
		le32(&out, crc)
		le32(&out, uint32(len(e.data)))
		le32(&out, uint32(len(e.data)))
		le16(&out, uint16(len(e.name)))
		le16(&out, 0)
		out.WriteString(e.name)
		out.Write(e.data)

		le32(&central, 0x02014b50)
		for _, v := range []uint16{20, 20, 0, 0, 0, 0} {
			le16(&central, v)
		}
		le32(&central, crc)
		le32(&central, uint32(len(e.data)))
		le32(&central, uint32(len(e.data)))
		le16(&central, uint16(len(e.name)))
		for _, v := range []uint16{0, 0, 0, 0} {
			le16(&central, v)
		}
		le32(&central, 0)
		le32(&central, offset)
		central.WriteString(e.name)
	}
	centralOffset, centralSize := uint32(out.Len()), uint32(central.Len())
	out.Write(central.Bytes())
	le32(&out, 0x06054b50)
	le16(&out, 0)
	le16(&out, 0)
	le16(&out, uint16(len(entries)))
	le16(&out, uint16(len(entries)))
	le32(&out, centralSize)
	le32(&out, centralOffset)
	le16(&out, 0)
	return out.Bytes()
}

func classify(name string, data []byte) string {
	mime, reason := ClassifyUpload(name, data)
	if reason != "" {
		return "err:" + reason
	}
	return mime
}

func TestOfficeUploadsRequireBoundedOOXMLZipStructureAndReturnOfficeMimes(t *testing.T) {
	common := []zipEntry{{"[Content_Types].xml", []byte("<Types/>")}, {"_rels/.rels", []byte("<Relationships/>")}}
	for _, c := range []struct{ name, root, mime string }{
		{"report.docx", "word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"sheet.xlsx", "xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"slides.pptx", "ppt/presentation.xml", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	} {
		entries := append(append([]zipEntry{}, common...), zipEntry{c.root, []byte("<root/>")})
		if got := classify(c.name, zipStored(entries)); got != c.mime {
			t.Fatalf("%s: %s", c.name, got)
		}
		for what, data := range map[string][]byte{
			"generic archive":       zipStored([]zipEntry{{"arbitrary.bin", []byte("payload")}}),
			"missing document root": zipStored(common),
			"content types alone":   zipStored(common[:1]),
			"truncated archive":     []byte("PK\x03\x04"),
		} {
			if got := classify(c.name, data); got != "err:content_mismatch" {
				t.Fatalf("%s %s: %s", what, c.name, got)
			}
		}
	}

	overlapping := zipStored([]zipEntry{{"[Content_Types].xml", []byte("<Types/>")}, {"_rels/.rels", []byte("<Relationships/>")}, {"word/document.xml", []byte("<root/>")}})
	eocd := len(overlapping) - 22
	centralOffset := int(binary.LittleEndian.Uint32(overlapping[eocd+16 : eocd+20]))
	extended := uint32(centralOffset - (30 + len("[Content_Types].xml")))
	for _, at := range []int{18, 22, centralOffset + 20, centralOffset + 24} {
		binary.LittleEndian.PutUint32(overlapping[at:at+4], extended)
	}
	if got := classify("report.docx", overlapping); got != "err:content_mismatch" {
		t.Fatalf("overlapping local entries are rejected: %s", got)
	}

	base := []zipEntry{{"[Content_Types].xml", []byte("<Types/>")}, {"_rels/.rels", []byte("<Relationships/>")}, {"word/document.xml", []byte("<root/>")}}
	many := append([]zipEntry{}, base...)
	for i := 0; i < 4094; i++ {
		many = append(many, zipEntry{fmt.Sprintf("filler/%d.bin", i), nil})
	}
	if got := classify("report.docx", zipStored(many)); got != "err:content_mismatch" {
		t.Fatalf("entry-count limit is enforced: %s", got)
	}
	large := append([]zipEntry{}, base...)
	for i := 0; i < 1024; i++ {
		large = append(large, zipEntry{fmt.Sprintf("%s-%d", strings.Repeat("x", 1020), i), nil})
	}
	if got := classify("report.docx", zipStored(large)); got != "err:content_mismatch" {
		t.Fatalf("central-directory size limit is enforced: %s", got)
	}
}

func TestQueuedUploadsWaitForTheTwoSlotsInsteadOfFailing(t *testing.T) {
	e, _, token := uploadEnv(t, 30*time.Second)
	slow := "/s/" + token + "/api/upload?name=slow.txt"
	first, second := e.partialUpload(slow), e.partialUpload(slow)
	waitPermit(t, "two slow bodies should hold both upload permits", func() bool { return e.portal.uploads.InUse() == UploadSlots })
	n := UploadInflightPerShare - 2
	results := make(chan int, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			r, _ := e.upload(token, fmt.Sprintf("photo-%d.txt", i), "application/octet-stream", []byte(fmt.Sprintf("photo %d", i)))
			results <- r.StatusCode
		}(i)
	}
	time.Sleep(400 * time.Millisecond)
	if len(results) != 0 {
		t.Fatal("名額滿了要排隊，不能先回 429")
	}
	for _, c := range []net.Conn{first, second} {
		if _, err := c.Write(bytes.Repeat([]byte("a"), 1048576)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []net.Conn{first, second} {
		if s := responseStatus(t, c); s != 200 {
			t.Fatal(s)
		}
	}
	for i := 0; i < n; i++ {
		if s := <-results; s != 200 {
			t.Fatal(s)
		}
	}
	if got := inboxCount(t, filepath.Join(e.root, "share-upload-tests", "inbox")); got != UploadInflightPerShare {
		t.Fatal(got)
	}
}

func TestABatchOfTenPhonePhotosFitsTheLimits(t *testing.T) {
	if MaxAttachments < 10 || UploadsPerMin < 2*10 || InboxMaxFiles < 10 || InboxMaxBytes < 10*8*1024*1024 {
		t.Fatal("10 張照片再重傳一輪要放得下")
	}
}

func TestOneShareCannotTakeEveryUploadQueueSlot(t *testing.T) {
	e, _, tokenA := uploadEnv(t, 30*time.Second)
	_, tokenB := e.shareBot("share-upload-tests-b", core.ProfileRestricted)
	slow := "/s/" + tokenA + "/api/upload?name=slow.txt"
	first, second := e.partialUpload(slow), e.partialUpload(slow)
	waitPermit(t, "two slow bodies should hold both upload permits", func() bool { return e.portal.uploads.InUse() == UploadSlots })
	n := UploadInflightPerShare - 2
	results := make(chan int, n+1)
	for i := 0; i < n; i++ {
		go func(i int) {
			r, _ := e.upload(tokenA, fmt.Sprintf("a-%d.txt", i), "application/octet-stream", []byte(fmt.Sprintf("a %d", i)))
			results <- r.StatusCode
		}(i)
	}
	waitPermit(t, "A's extra uploads should be waiting in the queue", func() bool { return e.portal.uploadQueue.InUse() == n })
	r, out := e.upload(tokenA, "over.txt", "application/octet-stream", []byte("over"))
	if r.StatusCode != 429 || out["what"] != "upload_per_share" {
		t.Fatal(r.StatusCode, out)
	}
	if e.portal.uploadQueue.InUse() > n {
		t.Fatal(e.portal.uploadQueue.InUse())
	}
	bDone := make(chan int, 1)
	go func() {
		r, _ := e.upload(tokenB, "b.txt", "application/octet-stream", []byte("b"))
		bDone <- r.StatusCode
	}()
	time.Sleep(200 * time.Millisecond)
	if len(bDone) != 0 {
		t.Fatal("B 應該在排隊等名額，不是被 A 擋掉")
	}
	for _, c := range []net.Conn{first, second} {
		if _, err := c.Write(bytes.Repeat([]byte("a"), 1048576)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []net.Conn{first, second} {
		if s := responseStatus(t, c); s != 200 {
			t.Fatal(s)
		}
	}
	if s := <-bDone; s != 200 {
		t.Fatal(s)
	}
	for i := 0; i < n; i++ {
		if s := <-results; s != 200 {
			t.Fatal(s)
		}
	}
}

func TestPerShareUploadPermitsAreReleasedOnTimeout(t *testing.T) {
	e, id, token := uploadEnv(t, 50*time.Millisecond)
	slow := "/s/" + token + "/api/upload?name=slow.txt"
	first, second := e.partialUpload(slow), e.partialUpload(slow)
	waitPermit(t, "two slow bodies should hold both upload permits", func() bool { return e.portal.uploads.InUse() == UploadSlots })
	if r, _ := e.upload(token, "late.txt", "application/octet-stream", []byte("late")); r.StatusCode != 429 {
		t.Fatal(r.StatusCode)
	}
	_ = first.Close()
	_ = second.Close()
	waitPermit(t, "closing the slow bodies should return both upload permits", func() bool {
		return e.portal.uploads.InUse() == 0 && e.portal.shareUploads.Active(id) == 0
	})
	for i := 0; i < UploadInflightPerShare; i++ {
		if r, out := e.upload(token, fmt.Sprintf("ok-%d.txt", i), "application/octet-stream", []byte("ok")); r.StatusCode != 200 {
			t.Fatalf("逾時與斷線的 permit 都要放掉（第 %d 個）: %d %v", i, r.StatusCode, out)
		}
	}
}

func TestLegacyOfficeUploadsNeedAnOLE2HeaderAndOnlyXLSAlsoTakesTextExports(t *testing.T) {
	ole := func(tail string) []byte { return append(append([]byte{}, ole2Magic...), tail...) }
	utf16 := []byte{0xff, 0xfe}
	for _, r := range "<html></html>" {
		utf16 = append(utf16, byte(r), 0)
	}
	for _, c := range []struct {
		name string
		data []byte
		want string
	}{
		{"20624_20261130_1(monthly).xls", ole("\x00\x00rest"), "application/vnd.ms-excel"},
		{"memo.DOC", ole("\x00"), "application/msword"},
		{"deck.ppt", ole("\x00"), "application/vnd.ms-powerpoint"},
		{"bank.xls", []byte("\ufeff  <html><table><tr><td>\u91d1\u984d</td></tr></table></html>"), "application/vnd.ms-excel"},
		{"bank.xls", []byte("<html><td>\xaa\xf7\xc3\x42</td></html>"), "application/vnd.ms-excel"},
		{"ss.xls", []byte("<?xml version=\"1.0\"?><Workbook/>"), "application/vnd.ms-excel"},
		{"tab.xls", []byte("\u65e5\u671f\tamount\n2026-11-30\t100\n"), "application/vnd.ms-excel"},
		{"u16.xls", utf16, "application/vnd.ms-excel"},
		{"random.xls", []byte("\x01\x02\x00\xff\xfe\x80garbage"), "err:content_mismatch"},
		{"random.xls", []byte("<html>\x00</html>"), "err:content_mismatch"},
		{"memo.doc", []byte("<html><body>hi</body></html>"), "err:content_mismatch"},
		{"deck.ppt", []byte("plain text"), "err:content_mismatch"},
		{"a.xlsx", ole("\x00"), "err:content_mismatch"},
	} {
		if got := classify(c.name, c.data); got != c.want {
			t.Fatalf("%s %q: %s", c.name, c.data, got)
		}
	}
}

func TestUploadsAreCheckedByNameSizeAndContent(t *testing.T) {
	e := newEnv(t)
	_, token := e.shareBot("pub", core.ProfileRestricted)
	for _, c := range []struct {
		name   string
		data   string
		status int
	}{
		{".env", "A=1", 400}, {"id_rsa", "x", 400}, {"db.sqlite3", "x", 400}, {"...", "x", 400},
		{"run.exe", "MZ\x90\x00", 415}, {"photo.png", "<script>alert(1)</script>", 415},
		{"notes.txt", "bin\x00ary", 415}, {"empty.txt", "", 400},
	} {
		if r, out := e.upload(token, c.name, "image/png", []byte(c.data)); r.StatusCode != c.status {
			t.Fatalf("%s: %d %v", c.name, r.StatusCode, out)
		}
	}
	if r, _ := e.upload(token, "big.txt", "image/png", bytes.Repeat([]byte("a"), MaxUpload+1)); r.StatusCode != 413 {
		t.Fatal(r.StatusCode)
	}
	r, v := e.upload(token, "../../etc/報表 v2.csv", "image/png", []byte("a,b\n1,2\n"))
	if r.StatusCode != 200 || v["name"] != "報表 v2.csv" || v["mime"] != "text/plain" {
		t.Fatal(r.StatusCode, v)
	}
	id := v["id"].(string)
	if !StoredNameOK(id) {
		t.Fatal(id)
	}
	st, err := os.Stat(filepath.Join(e.root, "pub", "inbox", id))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(err, st)
	}
	if r, _ := e.upload(token, "p.png", "image/png", []byte("\x89PNG\r\n\x1a\n rest")); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	if r, out := e.post("/s/"+token+"/api/messages", map[string]any{"text": "看附件", "client_request_id": "c9", "attachments": []string{id}}); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, out)
	}
	m := listMsgs(t, e, token)["messages"].([]any)[0].(map[string]any)
	if m["text"] != "看附件" || fmt.Sprint(m["attachments"]) != "[map[name:報表 v2.csv]]" {
		t.Fatal(m)
	}

	_, tokenCJK := e.shareBot("cjk-bot", core.ProfileRestricted)
	r, vc := e.upload(tokenCJK, strings.Repeat("資", 60)+".txt", "image/png", []byte("test content"))
	if r.StatusCode != 200 || !StoredNameOK(vc["id"].(string)) {
		t.Fatal(r.StatusCode, vc)
	}
	if r, out := e.post("/s/"+tokenCJK+"/api/messages", map[string]any{"text": "cjk attachment", "client_request_id": "cjk60", "attachments": []string{vc["id"].(string)}}); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, out)
	}
	if r, _ := e.upload(token, strings.Repeat("資", 80)+".txt", "image/png", []byte("test content")); r.StatusCode != 400 {
		t.Fatal(r.StatusCode)
	}

	multipart := func(field, filename string, data string) (*http.Response, map[string]any) {
		body := "--XyZ\r\nContent-Disposition: form-data; name=\"" + field + "\"; filename=\"" + filename + "\"\r\nContent-Type: application/octet-stream\r\n\r\n" + data + "\r\n--XyZ--\r\n"
		return e.upload(token, "", "multipart/form-data; boundary=XyZ", []byte(body))
	}
	if r, v := multipart("file", "../說明.md", "# hi\n"); r.StatusCode != 200 || v["name"] != "說明.md" {
		t.Fatal(r.StatusCode, v)
	}
	if r, _ := multipart("file", "x.png", "<?php"); r.StatusCode != 415 {
		t.Fatal(r.StatusCode)
	}
	if r, _ := multipart("other", "a.txt", "x"); r.StatusCode != 400 {
		t.Fatal("沒有 file 欄位", r.StatusCode)
	}
}

func TestAnInboxSwappedForASymlinkIsNeverWrittenThrough(t *testing.T) {
	e := newEnv(t)
	_, token := e.shareBot("pub", core.ProfileRestricted)
	elsewhere := filepath.Join(e.root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(e.root, "pub", "inbox")
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, inbox); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.upload(token, "a.txt", "", []byte("hi")); r.StatusCode != 503 {
		t.Fatal(r.StatusCode)
	}
	if inboxCount(t, elsewhere) != 0 {
		t.Fatal("wrote through the symlink")
	}
}

func concurrentQuotaUploads(t *testing.T, e *env, botID, token string, data []byte) (int, int) {
	t.Helper()
	secondAtLock := make(chan struct{})
	secondStatus := make(chan int, 1)
	var once, onceSecond sync.Once
	RacePoint = func(point, key string) {
		switch {
		case point == "share_upload_before_authority_lock" && key == botID+":second.txt":
			onceSecond.Do(func() { close(secondAtLock) })
		case point == "share_upload_after_authority_lock" && key == botID:
			once.Do(func() {
				go func() {
					r, _ := e.upload(token, "second.txt", "", data)
					secondStatus <- r.StatusCode
				}()
				<-secondAtLock
			})
		}
	}
	t.Cleanup(func() { RacePoint = nil })
	r, _ := e.upload(token, "first.txt", "", data)
	return r.StatusCode, <-secondStatus
}

func oneOKOneFull(t *testing.T, a, b int) {
	t.Helper()
	if !(a == 200 && b == 507 || a == 507 && b == 200) {
		t.Fatalf("statuses=(%d,%d)", a, b)
	}
}

func TestConcurrentUploadsCannotExceedTheByteQuota(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("byte-quota", core.ProfileRestricted)
	inbox := filepath.Join(e.root, "byte-quota", "inbox")
	f, err := os.Create(filepath.Join(inbox, "seed.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(190 * 1024 * 1024); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	a, b := concurrentQuotaUploads(t, e, id, token, bytes.Repeat([]byte("a"), 9*1024*1024))
	oneOKOneFull(t, a, b)
	ents, _ := os.ReadDir(inbox)
	var used int64
	for _, en := range ents {
		info, _ := en.Info()
		used += info.Size()
	}
	if uint64(used) > InboxMaxBytes {
		t.Fatal(used)
	}
}

func TestConcurrentUploadsCannotExceedTheFileQuota(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("file-quota", core.ProfileRestricted)
	inbox := filepath.Join(e.root, "file-quota", "inbox")
	for n := 0; n < 299; n++ {
		if err := writeFile(filepath.Join(inbox, fmt.Sprintf("seed-%d.txt", n)), "x"); err != nil {
			t.Fatal(err)
		}
	}
	a, b := concurrentQuotaUploads(t, e, id, token, []byte("x"))
	oneOKOneFull(t, a, b)
	if n := inboxCount(t, inbox); n > InboxMaxFiles {
		t.Fatal(n)
	}
}

func TestAnUploadAdmittedBeforeRotationIsRejectedAfterRotation(t *testing.T) {
	e := newEnv(t)
	id, old := e.shareBot("upload-revoke", core.ProfileRestricted)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	RacePoint = func(point, bot string) {
		if point == "share_upload_after_bot_for" && bot == id {
			once.Do(func() { close(entered); <-release })
		}
	}
	t.Cleanup(func() { RacePoint = nil })
	status := make(chan int, 1)
	go func() {
		r, _ := e.upload(old, "late.txt", "", []byte("late bytes"))
		status <- r.StatusCode
	}()
	<-entered
	neu, err := core.RotateShare(bg, e.store, id)
	if err != nil || neu == nil {
		t.Fatal(err)
	}
	if got, _ := core.ResolveShare(bg, e.store, old); got != nil {
		t.Fatal(*got)
	}
	close(release)
	if s := <-status; s != 404 {
		t.Fatalf("舊 token 的請求不能在輪替後寫入: %d", s)
	}
	if n := inboxCount(t, filepath.Join(e.root, "upload-revoke", "inbox")); n != 0 {
		t.Fatal(n)
	}
	if got, _ := core.ResolveShare(bg, e.store, *neu); got == nil || *got != id {
		t.Fatal(got)
	}
}

func TestUploadNamesAreCleaned(t *testing.T) {
	for raw, want := range map[string]string{
		"C:\\Users\\me\\a b.txt": "a b.txt",
		"x;rm -rf $HOME.md":      "x_rm -rf _HOME.md",
		"evil\u202egnp.txt":      "evil_gnp.txt",
	} {
		if got, ok := CleanUploadName(raw); !ok || got != want {
			t.Fatalf("%q: %q %v", raw, got, ok)
		}
	}
	for _, bad := range []string{"", ".bashrc", "..", "a/", "key.pem", "prod.db", "secrets.env", strings.Repeat("a", 121)} {
		if got, ok := CleanUploadName(bad); ok {
			t.Fatalf("%q -> %q", bad, got)
		}
	}
	cleaned60, ok := CleanUploadName(strings.Repeat("資", 60) + ".txt")
	stored60 := "01ARZ3NDEKTSV4RRFFQ69G5FAV-" + cleaned60
	if !ok || len(stored60) != 211 || !StoredNameOK(stored60) {
		t.Fatal(len(stored60))
	}
	if _, ok := CleanUploadName(strings.Repeat("資", 80) + ".txt"); ok {
		t.Fatal("80 CJK chars exceed byte limit")
	}
	for _, c := range []struct{ name, data, want string }{
		{"a.pdf", "%PDF-1.7", "application/pdf"},
		{"a.pdf", "<html>", "err:content_mismatch"},
		{"a.sh.exe", "MZ", "err:unsupported_type"},
	} {
		if got := classify(c.name, []byte(c.data)); got != c.want {
			t.Fatal(c.name, got)
		}
	}
}
