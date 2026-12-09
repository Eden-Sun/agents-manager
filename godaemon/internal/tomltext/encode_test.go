package tomltext

import (
	"encoding/json"
	"os"
	"testing"
)

type pServer struct {
	Listen   string `toml:"listen"`
	External *bool  `toml:"external"`
	Flags    []bool `toml:"flags"`
}

type pHost struct {
	Name string   `toml:"name"`
	Port uint16   `toml:"port"`
	Opts []string `toml:"opts,omitempty"`
}

type pInner struct {
	X float64 `toml:"x"`
}

type pOuter struct {
	Inner pInner `toml:"inner"`
}

type pDoc struct {
	Title      string    `toml:"title"`
	Count      int64     `toml:"count"`
	Ratio      float64   `toml:"ratio"`
	Whole      float64   `toml:"whole"`
	On         bool      `toml:"on"`
	Tags       []string  `toml:"tags"`
	Empty      []string  `toml:"empty"`
	Nums       []int64   `toml:"nums"`
	Grid       [][]int64 `toml:"grid"`
	NestedTags []bool    `toml:"nested_tags"`
	Opt        *string   `toml:"opt"`
	Server     pServer   `toml:"server"`
	Hosts      []pHost   `toml:"hosts"`
	NoneHosts  []pHost   `toml:"none_hosts"`
	Outer      pOuter    `toml:"outer"`
	Quoted     string    `toml:"quoted"`
}

func TestEncodeMatchesRustTomlPretty(t *testing.T) {
	data, err := os.ReadFile("testdata/toml_edit_fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Pretty []struct {
			Variant int    `json:"variant"`
			Text    string `json:"text"`
		} `json:"pretty"`
	}
	if err := json.Unmarshal(data, &fx); err != nil || len(fx.Pretty) != 2 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range fx.Pretty {
		d := sampleDoc(c.Variant)
		got, err := Encode(d)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.Text {
			t.Errorf("variant %d:\n got %q\nwant %q", c.Variant, got, c.Text)
		}
	}
}

func sampleDoc(variant int) pDoc {
	no := false
	d := pDoc{
		Title:      "hi \"there\"\nnext",
		Count:      -3,
		Ratio:      0.25,
		Whole:      4,
		On:         true,
		Tags:       []string{"a", "b'c"},
		Empty:      []string{},
		Nums:       []int64{1, 2, 3},
		Grid:       [][]int64{{1}, {}},
		NestedTags: []bool{true, false},
		Server:     pServer{Listen: "127.0.0.1:7788", Flags: []bool{}},
		Hosts:      []pHost{{Name: "h1", Port: 22}, {Name: "h2", Port: 2200, Opts: []string{"-o", "X=1"}}},
		NoneHosts:  []pHost{},
		Outer:      pOuter{Inner: pInner{X: 1e20}},
		Quoted:     "it's",
	}
	if variant == 1 {
		s := "set"
		d.Opt = &s
		d.Server.External = &no
	}
	return d
}

type aIdent struct {
	Name string            `toml:"name"`
	Kind string            `toml:"kind"`
	Host string            `toml:"host,omitempty"`
	Env  map[string]string `toml:"env"`
	Args []string          `toml:"args"`
}

type aHost struct {
	DaemonURL     *string  `toml:"daemon_url"`
	Name          string   `toml:"name"`
	SSH           string   `toml:"ssh"`
	SSHPort       uint16   `toml:"ssh_port,omitdefault=22"`
	SSHOpts       []string `toml:"ssh_opts,omitempty"`
	HerdrSession  string   `toml:"herdr_session"`
	RemotePath    string   `toml:"remote_path"`
	SharedSession bool     `toml:"shared_session,omitempty"`
}

type aDoc struct {
	Title      string   `toml:"title"`
	Identities []aIdent `toml:"identities,omitempty"`
	Hosts      []aHost  `toml:"hosts,omitempty"`
}

func TestEncodeMatchesRustArrayOfTables(t *testing.T) {
	data, err := os.ReadFile("testdata/toml_edit_fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		AOT []struct {
			Variant int    `json:"variant"`
			Text    string `json:"text"`
		} `json:"aot"`
	}
	if err := json.Unmarshal(data, &fx); err != nil || len(fx.AOT) != 3 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range fx.AOT {
		got, err := Encode(aotSample(c.Variant))
		if err != nil {
			t.Fatal(err)
		}
		if got != c.Text {
			t.Errorf("aot variant %d:\n got %q\nwant %q", c.Variant, got, c.Text)
		}
	}
}

func aotSample(v int) aDoc {
	d := aDoc{Title: "t"}
	switch v {
	case 1:
		d.Identities = []aIdent{{Name: "cc1", Kind: "claude", Env: map[string]string{}, Args: []string{}}}
	case 2:
		d.Identities = []aIdent{
			{Name: "cc1", Kind: "claude", Host: "mac", Env: map[string]string{"B": "x y", "A": "1"}, Args: []string{"--x"}},
			{Name: "ag2", Kind: "agy", Env: map[string]string{}, Args: []string{}},
		}
	}
	if v > 0 {
		box := "http://x"
		d.Hosts = []aHost{
			{Name: "mac", SSH: "u@h", SSHPort: 22, HerdrSession: "agents-manager"},
			{DaemonURL: &box, Name: "box", SSH: "u@b", SSHPort: 2200, SSHOpts: []string{"-p 1"}, HerdrSession: "s", RemotePath: "/opt", SharedSession: true},
		}
	}
	return d
}
