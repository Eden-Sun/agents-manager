package bracelet

import (
	"testing"
	"time"
)

func bruteBracelets(n, k int) uint64 {
	seen := map[string]bool{}
	beads := make([]byte, n)
	var count uint64
	var rec func(i int)
	rec = func(i int) {
		if i == n {
			if beads[0] == beads[n-1] {
				return
			}
			best := ""
			for _, rev := range []bool{false, true} {
				for s := 0; s < n; s++ {
					b := make([]byte, n)
					for j := 0; j < n; j++ {
						idx := (s + j) % n
						if rev {
							idx = (s - j + 2*n) % n
						}
						b[j] = beads[idx]
					}
					if best == "" || string(b) < best {
						best = string(b)
					}
				}
			}
			if !seen[best] {
				seen[best] = true
				count++
			}
			return
		}
		for c := 0; c < k; c++ {
			if i > 0 && beads[i-1] == byte('a'+c) {
				continue
			}
			beads[i] = byte('a' + c)
			rec(i + 1)
		}
	}
	rec(0)
	return count
}

func TestHiddenSmallValuesMatchExhaustiveEnumeration(t *testing.T) {
	for n := 3; n <= 11; n++ {
		for k := 1; k <= 5; k++ {
			if n > 9 && k > 4 {
				continue
			}
			if got, want := Count(uint64(n), uint64(k)), bruteBracelets(n, k)%998244353; got != want {
				t.Errorf("Count(%d, %d) = %d, want %d", n, k, got, want)
			}
		}
	}
}

func TestHiddenLargeValues(t *testing.T) {
	for _, c := range [][3]uint64{
		{1000000000000, 1000000000, 141913915},
		{1996488706, 3, 503101001},
		{998244353, 2, 0},
		{998244353, 5, 206014985},
		{999242597353, 7, 961207185},
		{998244353000, 123456789, 317320301},
		{963761198400, 2, 1},
		{963761198400, 3, 46884099},
		{963761198400, 999999937, 867290577},
		{999999999989, 12345, 527393625},
		{549755813888, 4, 634512550},
		{999999999999, 998244353, 0},
		{999999999998, 998244354, 0},
		{3, 1000000000, 99809313},
		{4, 1000000000, 509792308},
		{100, 2, 1},
		{101, 2, 0},
		{30, 3, 17920860},
		{720720, 10, 207998228},
		{999999000001, 6, 322395984},
		{999998000002, 6, 282131324},
		{600851475143, 17, 987413232},
	} {
		start := time.Now()
		got := Count(c[0], c[1])
		if got != c[2] {
			t.Errorf("Count(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("Count(%d, %d) took %s, limit 2s", c[0], c[1], d)
		}
	}
}
