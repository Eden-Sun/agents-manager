package regexdiff

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestQualityDriver(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("QUALITY_CASES"))
	if err != nil {
		t.Skip()
	}
	var qualityCases [][2]string
	if err := json.Unmarshal(raw, &qualityCases); err != nil {
		t.Fatal(err)
	}
	var from int
	fmt.Sscan(os.Getenv("QUALITY_FROM"), &from)
	for i := from; i < len(qualityCases); i++ {
		fmt.Printf("\nQSTART %d\n", i)
		start := time.Now()
		w, d, p := qualityCall(qualityCases[i][0], qualityCases[i][1])
		out, _ := json.Marshal(map[string]any{"i": i, "w": w, "d": d, "panic": p, "ms": float64(time.Since(start).Microseconds()) / 1000})
		fmt.Printf("\nQRESULT %s\n", out)
	}
}

func qualityCall(a, b string) (w string, d bool, p string) {
	defer func() {
		if r := recover(); r != nil {
			p = fmt.Sprint(r)
		}
	}()
	w, d = Distinguish(a, b)
	return
}
