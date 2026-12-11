package apicap

import (
	"encoding/json"
	"testing"
)

func TestPutRequestPresence(t *testing.T) {
	var a, b, c PutRequest
	_ = json.Unmarshal([]byte(`{}`), &a)
	_ = json.Unmarshal([]byte(`{"cap_usd":null}`), &b)
	_ = json.Unmarshal([]byte(`{"cap_usd":5}`), &c)
	if a.CapUSD.Present || !b.CapUSD.Present || b.CapUSD.Value != nil || c.CapUSD.Value == nil || *c.CapUSD.Value != 5 {
		t.Fatal(a, b, c)
	}
	if FormatUSDPretty(10.5) != "10.5" || FormatUSDPretty(0) != "0" {
		t.Fatal(FormatUSDPretty(10.5))
	}
	cap, since := 1.0, "x"
	if Check(900_000, 200_000, &cap, &since) == nil || Check(900_000, 100_000, &cap, &since) != nil {
		t.Fatal("check")
	}
}
