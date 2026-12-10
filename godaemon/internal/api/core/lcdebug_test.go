package core

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLcErrorsRenderLikeRustsDerivedDebug(t *testing.T) {
	up := "x"
	for _, c := range []struct {
		err  error
		want string
	}{
		{&ports.LcError{Kind: ports.LcNotFound, Message: "identity"}, `NotFound("identity")`},
		{&ports.LcError{Kind: ports.LcBad, Message: `a "q"` + "\n"}, `Bad("a \"q\"\n")`},
		{&ports.LcError{Kind: ports.LcUpstream, Cause: errors.New("db down")}, `Upstream("db down")`},
		{errors.New("plain"), `Upstream("plain")`},
		{&ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{}}, `Forbidden(Object {})`},
		{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"z": nil, "a": []any{"s", 1, true}, "f": 1.5, "g": float64(2), "p": &up, "l": []string{}}},
			`Unavailable(Object {"a": Array [String("s"), Number(1), Bool(true)], "f": Number(1.5), "g": Number(2.0), "l": Array [], "p": String("x"), "z": Null})`},
		{&ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"m": map[string]any{"k": "名字"}}}, `BadValue(Object {"m": Object {"k": String("名字")}})`},
	} {
		if got := lcDebug(c.err); got != c.want {
			t.Fatalf("got  %s\nwant %s", got, c.want)
		}
	}
	for k := range lcVariant {
		if lcVariant[k] == "" {
			t.Fatal(k)
		}
	}
	if len(lcVariant) != 10 {
		t.Fatal("every Rust LcError variant has a name")
	}
}
