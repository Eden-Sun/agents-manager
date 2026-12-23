package ports

import (
	"errors"
	"testing"
)

func TestLcErrorsRenderLikeRustsDerivedDebug(t *testing.T) {
	up := "x"
	for _, c := range []struct {
		err  error
		want string
	}{
		{&LcError{Kind: LcNotFound, Message: "identity"}, `NotFound("identity")`},
		{&LcError{Kind: LcBad, Message: `a "q"` + "\n"}, `Bad("a \"q\"\n")`},
		{&LcError{Kind: LcUpstream, Cause: errors.New("db down")}, `Upstream("db down")`},
		{errors.New("plain"), `Upstream("plain")`},
		{&LcError{Kind: LcForbidden, Body: map[string]any{}}, `Forbidden(Object {})`},
		{&LcError{Kind: LcUnavailable, Body: map[string]any{"z": nil, "a": []any{"s", 1, true}, "f": 1.5, "g": float64(2), "p": &up, "l": []string{}}},
			`Unavailable(Object {"a": Array [String("s"), Number(1), Bool(true)], "f": Number(1.5), "g": Number(2.0), "l": Array [], "p": String("x"), "z": Null})`},
		{&LcError{Kind: LcUpstream, Message: "zero\u200bwidth"}, `Upstream("zero\u{200b}width")`},
		{&LcError{Kind: LcNotFoundValue, Body: map[string]any{}}, `NotFoundValue(Object {})`},
		{&LcError{Kind: LcBadValue, Body: map[string]any{"m": map[string]any{"k": "名字"}}}, `BadValue(Object {"m": Object {"k": String("名字")}})`},
	} {
		if got := LcDebug(c.err); got != c.want {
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
