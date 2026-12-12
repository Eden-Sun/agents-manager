package axumjson_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type basicIn struct {
	_    struct{} `serde:"Basic"`
	Name string   `json:"name"`
	N    int64    `json:"n"`
	Flag bool     `json:"flag"`
}

type optsIn struct {
	_    struct{} `serde:"Opts"`
	A    *string  `json:"a"`
	U    *uint32  `json:"u"`
	F    *float64 `json:"f"`
	List []string `json:"list" serde:"default"`
	On   bool     `json:"on" serde:"default"`
}

type innerIn struct {
	_ struct{} `serde:"Inner"`
	X uint8    `json:"x"`
}

type nestedIn struct {
	_     struct{}         `serde:"Nested"`
	Inner innerIn          `json:"inner"`
	Items []innerIn        `json:"items"`
	M     map[string]int64 `json:"m"`
}

type strictIn struct {
	_ struct{} `serde:"Strict,deny_unknown_fields"`
	A string   `json:"a"`
	B *bool    `json:"b"`
}

type oneIn struct {
	_ struct{} `serde:"One"`
	V any      `json:"v"`
}

type folderIn map[string]any

func (f *folderIn) SerdeTagged() (string, string, []axumjson.Variant) {
	return "ShareFolderIn", "kind", []axumjson.Variant{{Tag: "new", Rust: "New", Fields: []string{"name"}}, {Tag: "existing", Rust: "Existing", Fields: []string{"path"}}}
}

func (f *folderIn) SetVariant(tag string, values []string) {
	*f = folderIn{"kind": tag, map[string]string{"new": "name", "existing": "path"}[tag]: values[0]}
}

type taggedIn struct {
	_      struct{} `serde:"Tagged"`
	Folder folderIn `json:"folder"`
}

type paramsIn struct {
	Need string  `json:"need"`
	Text string  `json:"text"`
	Opt  *string `json:"opt"`
	I    *int64  `json:"i"`
	U    *uint64 `json:"u"`
	On   *bool   `json:"on"`
}

func (p *paramsIn) params() []axumjson.Param {
	return []axumjson.Param{axumjson.Need("need", &p.Need), axumjson.Default("text", &p.Text), axumjson.Option("opt", &p.Opt),
		axumjson.OptionI64("i", &p.I), axumjson.OptionU64("u", &p.U), axumjson.OptionBool("on", &p.On)}
}

func goAnswer(t *testing.T, kind string, contentType *string, text string) any {
	t.Helper()
	if kind == "zh" {
		return []any{zhconvert.IsMostlySimplified(text), zhconvert.ToTraditional(text)}
	}
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(text))
	if contentType != nil {
		req.Header.Set("Content-Type", *contentType)
	}
	var dst any
	var rej axumjson.Rejection
	var err error
	p := &paramsIn{}
	switch kind {
	case "query":
		req = httptest.NewRequest(http.MethodGet, "/x?"+text, nil)
		dst, rej = p, axumjson.DecodeQuery(req, p.params()...)
	case "form":
		dst = p
		rej, err = axumjson.DecodeForm(req, p.params()...)
	case "optional":
		dst = &optsIn{List: []string{}}
		rej, err = axumjson.ReadOptional(req, dst)
		if contentType == nil {
			dst = nil
		}
	default:
		dst = map[string]any{"basic": &basicIn{}, "opts": &optsIn{List: []string{}}, "nested": &nestedIn{}, "strict": &strictIn{}, "one": &oneIn{}, "value": new(any), "tagged": &taggedIn{}}[kind]
		if dst == nil {
			t.Fatalf("unknown case %s", kind)
		}
		rej, err = axumjson.Read(req, dst)
	}
	if err != nil {
		t.Fatal(err)
	}
	if rej.Status != 0 {
		return map[string]any{"status": rej.Status, "message": rej.Message}
	}
	return map[string]any{"ok": dst}
}

func TestRejectionsAndConversionMatchRustByteForByte(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust_golden_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][3]*string
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/rust_golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(golden), "\n"), "\n")
	if len(cases) < 350 || len(lines) != len(cases) {
		t.Fatalf("%d cases, %d golden lines", len(cases), len(lines))
	}
	for i, c := range cases {
		got, err := serdejson.MarshalSortedString(goAnswer(t, *c[0], c[1], *c[2]))
		if err != nil {
			t.Fatal(err)
		}
		if rust := lines[i]; got != rust {
			ct := "<none>"
			if c[1] != nil {
				ct = *c[1]
			}
			t.Errorf("%s [%s] %.200q\nrust %.400s\ngo   %.400s", *c[0], ct, *c[2], rust, got)
		}
	}
}
