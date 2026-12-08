package core

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func svgMustBad(t *testing.T, s string) *SvgError {
	t.Helper()
	e := CheckSVG(s)
	if e == nil {
		t.Fatalf("expected an error for %q", s)
	}
	return e
}

func TestSvgTheRealCaseMissingSpaceBetweenAttributesIsCaughtWithLineAndColumn(t *testing.T) {
	s := "<svg xmlns=\"http://www.w3.org/2000/svg\">\n  <text x=\"540\" y=\"380\"font-size=\"100\">嗨</text>\n</svg>"
	e := svgMustBad(t, s)
	if e.Line != 2 || e.Col != 24 {
		t.Fatalf("指在少了空格的那個位置（f）：%+v", e)
	}
	if !strings.Contains(e.Message, "屬性之間少了空格") {
		t.Fatalf("%+v", e)
	}
	if !strings.Contains(SvgReminder("card.svg", e), "圖檔 card.svg 第 2 行第 24 欄格式壞了") {
		t.Fatalf("reminder: %s", SvgReminder("card.svg", e))
	}
}

func TestSvgWellFormedSVGsPass(t *testing.T) {
	for _, s := range []string{
		"<svg/>",
		"<?xml version=\"1.0\"?>\n<!-- c -->\n<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 10 10\"><text x='1' y=\"2\">a &amp; b &#x4E2D; &#20013;</text><path d=\"M0 0\"/></svg>\n",
		"<svg><text\n  x=\"1\"\n  y=\"2\"\n>多行屬性</text></svg>",
		"<!DOCTYPE svg [<!ENTITY nbsp \"&#160;\">]><svg><text>a&nbsp;b</text></svg>",
	} {
		if e := CheckSVG(s); e != nil {
			t.Fatalf("%q: %+v", s, e)
		}
	}
}

func TestSvgInvalidUTF8BytesAreCaughtEvenWhenTheLossyTextIsWellFormed(t *testing.T) {
	prefix := "<svg xmlns=\"http://www.w3.org/2000/svg\"><text>"
	data := append([]byte(prefix), []byte("\xFF</text></svg>")...)
	if e := CheckSVG(strings.ToValidUTF8(string(data), "�")); e != nil {
		t.Fatalf("lossy 版本本身是 well-formed: %+v", e)
	}
	e := CheckSVGBytes(data)
	if e == nil {
		t.Fatal("原始 bytes 不是合法 UTF-8")
	}
	if e.Line != 1 || e.Col != utf8.RuneCountInString(prefix)+1 {
		t.Fatalf("指在 0xFF 那個位置：%+v", e)
	}
	if !strings.Contains(e.Message, "不是合法 UTF-8 SVG") || !strings.Contains(e.Message, "0xFF") {
		t.Fatalf("%+v", e)
	}
}

func TestSvgInvalidUTF8WithUTF8EncodingDeclarationIsStillCaught(t *testing.T) {
	data := append([]byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<svg><text>"), []byte("\xC3</text></svg>")...)
	e := CheckSVGBytes(data)
	if e == nil || e.Line != 2 {
		t.Fatalf("宣告 UTF-8 也不能含非法位元組：%+v", e)
	}
}

func TestSvgValidUTF8BytesGoThroughTheXMLCheckUnchanged(t *testing.T) {
	if e := CheckSVGBytes([]byte("<svg><text>嗨 &amp; ÿ</text></svg>")); e != nil {
		t.Fatalf("%+v", e)
	}
	e := CheckSVGBytes([]byte("<svg><g></svg>"))
	if e == nil || !strings.Contains(e.Message, "</g>") {
		t.Fatalf("結構錯誤照樣抓：%+v", e)
	}
}

func TestSvgOtherShapesQuickXMLLetThroughAreCaught(t *testing.T) {
	if e := svgMustBad(t, "<svg><g></svg>"); !strings.Contains(e.Message, "</g>") {
		t.Fatalf("標籤配錯: %+v", e)
	}
	if e := svgMustBad(t, "<svg><g>"); !strings.Contains(e.Message, "沒有結束") {
		t.Fatalf("到檔尾沒結束: %+v", e)
	}
	if e := svgMustBad(t, "<svg/><svg/>"); !strings.Contains(e.Message, "根元素") {
		t.Fatalf("兩個根: %+v", e)
	}
	if e := svgMustBad(t, "<svg><text>a &nbsp; b</text></svg>"); !strings.Contains(e.Message, "實體") {
		t.Fatalf("未定義的實體: %+v", e)
	}
	if e := CheckSVG("<svg><text>AT&T</text></svg>"); e == nil {
		t.Fatal("裸 &（quick-xml 自己報）")
	}
	if e := svgMustBad(t, "<svg a=\"1\" a=\"2\"/>"); !strings.Contains(e.Message, "屬性") {
		t.Fatalf("重複屬性: %+v", e)
	}
	if e := svgMustBad(t, ""); !strings.Contains(e.Message, "根元素") {
		t.Fatalf("空檔: %+v", e)
	}
}

func TestSvgNumericCharacterReferencesMustNameXMLCharacters(t *testing.T) {
	for _, ref := range []string{"&#0;", "&#x1;", "&#xD800;", "&#xFFFE;", "&#x110000;"} {
		if CheckSVG(fmt.Sprintf("<svg>%s</svg>", ref)) == nil {
			t.Fatalf("%s is not an XML 1.0 character", ref)
		}
		if CheckSVG(fmt.Sprintf("<svg value=\"%s\"/>", ref)) == nil {
			t.Fatalf("attribute %s is not an XML 1.0 character", ref)
		}
		if CheckSVG(fmt.Sprintf("<!DOCTYPE svg><svg>%s</svg>", ref)) == nil {
			t.Fatalf("DOCTYPE does not permit %s", ref)
		}
		if CheckSVG(fmt.Sprintf("<!DOCTYPE svg><svg value=\"%s\"/>", ref)) == nil {
			t.Fatalf("DOCTYPE does not permit attribute %s", ref)
		}
	}
	for _, ref := range []string{"&#9;", "&#xA;", "&#xD;", "&#x20;", "&#xD7FF;", "&#xE000;", "&#xFFFD;", "&#x10000;", "&#x10FFFF;"} {
		if e := CheckSVG(fmt.Sprintf("<svg>%s</svg>", ref)); e != nil {
			t.Fatalf("%s is a legal XML 1.0 character: %+v", ref, e)
		}
		if e := CheckSVG(fmt.Sprintf("<svg value=\"%s\"/>", ref)); e != nil {
			t.Fatalf("attribute %s is legal: %+v", ref, e)
		}
		if e := CheckSVG(fmt.Sprintf("<!DOCTYPE svg><svg value=\"%s\"/>", ref)); e != nil {
			t.Fatalf("DOCTYPE still permits legal attribute %s: %+v", ref, e)
		}
	}
}

func TestSvgABareAmpersandInAnAttributeValueIsCaught(t *testing.T) {
	s := "<svg><a href=\"https://x.test/?a=1&b=2\"><text>t</text></a></svg>"
	e := svgMustBad(t, s)
	if !strings.Contains(e.Message, "屬性值裡的 `&`") {
		t.Fatalf("%+v", e)
	}
	if want := strings.IndexByte(s, '&') + 1; e.Col != want || e.Line != 1 {
		t.Fatalf("指在那個 `&`：%+v want col %d", e, want)
	}
	if !strings.Contains(svgMustBad(t, "<svg><text font-family=\"A&B\">x</text></svg>").Message, "屬性值裡的 `&`") {
		t.Fatal("font-family")
	}
	if !strings.Contains(svgMustBad(t, "<svg><text aria-label=\"R&D\">x</text></svg>").Message, "屬性值裡的 `&`") {
		t.Fatal("aria-label")
	}
	if e := CheckSVG("<svg><a href=\"?a=1&amp;b=2\"/></svg>"); e != nil {
		t.Fatalf("%+v", e)
	}
	if e := CheckSVG("<svg a=\"&#x4E2D;&lt;\"/>"); e != nil {
		t.Fatalf("%+v", e)
	}
	if e := CheckSVG("<!DOCTYPE svg [<!ENTITY x \"y\">]><svg a=\"&x;\"/>"); e != nil {
		t.Fatalf("%+v", e)
	}
}

func TestSvgTheSameErrorOnTheSameFileHasOneRequestID(t *testing.T) {
	e := svgMustBad(t, "<svg><g></svg>")
	again := svgMustBad(t, "<svg><g></svg>")
	if SvgRequestID("B1", "a.svg", "v1", e) != SvgRequestID("B1", "a.svg", "v1", again) {
		t.Fatal("同一個錯誤要同一個 id")
	}
	if SvgRequestID("B1", "a.svg", "v1", e) == SvgRequestID("B1", "b.svg", "v1", e) {
		t.Fatal("不同檔分開提醒")
	}
	other := svgMustBad(t, "<svg><g>")
	if SvgRequestID("B1", "a.svg", "v1", e) == SvgRequestID("B1", "a.svg", "v1", other) {
		t.Fatal("同一個檔換了錯誤要再提醒")
	}
	if SvgRequestID("B1", "a.svg", "v1", e) == SvgRequestID("B1", "a.svg", "v2", e) {
		t.Fatal("同一個檔換了版本要再提醒")
	}
}

func TestSvgVersionFingerprintTracksFileMetadataEpisodeAndContents(t *testing.T) {
	base := SvgVersionFingerprint(1, 2, 3, 4, []byte("broken"))
	if base != SvgVersionFingerprint(1, 2, 3, 4, []byte("broken")) {
		t.Fatal("同樣的輸入要同樣的指紋")
	}
	if base == SvgVersionFingerprint(1, 2, 4, 4, []byte("broken")) {
		t.Fatal("ctime 改變表示檔案曾被改寫")
	}
	if base == SvgVersionFingerprint(1, 2, 3, 5, []byte("broken")) {
		t.Fatal("修好後的新壞掉 episode 要有新指紋")
	}
	if base == SvgVersionFingerprint(1, 2, 3, 4, []byte("other")) {
		t.Fatal("內容改變要有新指紋")
	}
}

func TestSvgEpisodeGenerationAdvancesOnlyAfterARepair(t *testing.T) {
	tr := NewSvgTracker()
	if g := tr.MarkBroken("B1", "a.svg"); g != 0 {
		t.Fatalf("first broken generation = %d", g)
	}
	if g := tr.MarkBroken("B1", "a.svg"); g != 0 {
		t.Fatalf("still broken keeps generation = %d", g)
	}
	tr.MarkHealthy("B1", "a.svg")
	if g := tr.MarkBroken("B1", "a.svg"); g != 1 {
		t.Fatalf("after repair the new episode = %d", g)
	}
	tr.MarkHealthy("B1", "a.svg")
	tr.MarkHealthy("B1", "a.svg")
	if g := tr.MarkBroken("B1", "a.svg"); g != 2 {
		t.Fatalf("healthy again does not bump twice = %d", g)
	}
	tr.Forget("B1", "a.svg")
	if g := tr.MarkBroken("B1", "a.svg"); g != 0 {
		t.Fatalf("forget resets the episode = %d", g)
	}
}

func TestSvgClaimSkipsTheSameVersionAndPlanCheckFiltersSVGs(t *testing.T) {
	tr := NewSvgTracker()
	if !tr.Claim("B1", "a.svg", "v1") {
		t.Fatal("first claim")
	}
	if tr.Claim("B1", "a.svg", "v1") {
		t.Fatal("same version is not checked twice")
	}
	if !tr.Claim("B1", "a.svg", "v2") {
		t.Fatal("a new version is checked")
	}
	size := int64(10)
	big := int64(SvgMaxCheckBytes + 1)
	todo := tr.PlanCheck("B1", []SvgListFile{
		{Name: "card.SVG", Size: &size, ModifiedAt: "m"},
		{Name: "note.txt", Size: &size, ModifiedAt: "m"},
		{Name: "huge.svg", Size: &big, ModifiedAt: "m"},
		{Name: "x.svg", Version: "vv"},
		{Name: "x.svg", Version: "vv"},
	})
	if strings.Join(todo, ",") != "card.SVG,x.svg" {
		t.Fatalf("todo = %v", todo)
	}
	if tr.Claim("B1", "huge.svg", "m-"+strconv.FormatInt(big, 10)) {
		t.Fatal("oversized files are claimed so they are not retried")
	}
}

func TestSvgCheckGoldenTable(t *testing.T) {
	f, err := os.Open("testdata/svg_check_golden.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), "\t", 6)
		if len(parts) < 3 {
			t.Fatalf("bad row: %q", sc.Text())
		}
		rows++
		data, err := hex.DecodeString(parts[1])
		if err != nil {
			t.Fatalf("%s: %v", parts[0], err)
		}
		got := svgGoldenLine(CheckSVGBytes(data))
		want := strings.Join(parts[2:], "\t")
		if got != want {
			t.Errorf("%s\n  rust: %s\n  go:   %s", parts[0], want, got)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if rows < 500 {
		t.Fatalf("golden table has %d rows", rows)
	}
}

func svgGoldenLine(e *SvgError) string {
	if e == nil {
		return "OK"
	}
	msg := strings.NewReplacer("\n", "\\n", "\r", "\\r").Replace(e.Message)
	return fmt.Sprintf("ERR\t%d\t%d\t%s", e.Line, e.Col, msg)
}

func TestSvgManyAttributesAreCheckedInLinearTime(t *testing.T) {
	const count = 50000
	var b strings.Builder
	b.WriteString("<svg")
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, " a%d=\"%d\"", i, i)
	}
	b.WriteString("/>")
	start := time.Now()
	if e := CheckSVG(b.String()); e != nil {
		t.Fatalf("%+v", e)
	}
	dup := b.String()[:len(b.String())-2] + " a7=\"x\"/>"
	e := CheckSVG(dup)
	if e == nil || !strings.Contains(e.Message, "previous declaration at position 53") {
		t.Fatalf("first occurrence of a7 is at position 53: %+v", e)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("%d attributes took %s", count, d)
	}
}
