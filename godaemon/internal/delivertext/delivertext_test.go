package delivertext

import (
	"slices"
	"strings"
	"testing"
)

const (
	reply   = `{"message_id":"m","who":"assistant","when":"09:54","quote":"先拆 API\n第二行"}`
	image   = `{"id":"a","name":"x.png","mime":"image/png","size":1,"path":"/p/x.png"}`
	logFile = `{"id":"b","name":"x.log","mime":"text/plain","size":1,"path":"/p/x.log"}`
)

func p(s string) *string { return &s }

func TestAReplyIsRecognizedInItsComposedFormBeforeThePlainText(t *testing.T) {
	got := Candidates("好", nil, p(reply))
	if got[0] != "Re your 09:54 msg:\n> 先拆 API\n> 第二行\n\n好" || got[len(got)-1] != "好" {
		t.Fatalf("%q", got)
	}
}

func TestAReplyWithAttachmentsComposesTheReplyOverTheAttachmentText(t *testing.T) {
	got := Candidates("看這張", p("["+image+"]"), p(reply))
	if !strings.HasPrefix(got[0], "Re your 09:54 msg:\n> 先拆 API\n> 第二行\n\n看這張") {
		t.Fatalf("%q", got)
	}
	if got[1] != "看這張\n\n附加圖片（請讀取這個檔案來查看）：\n/p/x.png" || got[2] != "看這張" {
		t.Fatalf("%q", got)
	}
}

func TestAPlainMessageKeepsTheOldCandidates(t *testing.T) {
	if got := Candidates("hi", nil, nil); !slices.Equal(got, []string{"hi"}) {
		t.Fatalf("%q", got)
	}
}

func TestMixedAttachmentsAreCalledFilesAndAMalformedListIsIgnored(t *testing.T) {
	got := Candidates("看這些 \n", p("["+image+","+logFile+"]"), nil)
	if got[0] != "看這些\n\n附加檔案（請讀取這些檔案來查看）：\n/p/x.png\n/p/x.log" {
		t.Fatalf("%q", got)
	}
	if got := Candidates("hi", p(`[{"id":"a"}]`), p(`{"who":"user"}`)); !slices.Equal(got, []string{"hi"}) {
		t.Fatalf("%q", got)
	}
}
