package bracelet

import "testing"

func brute(n, k int) uint64 {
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

func TestBrute(t *testing.T) {
	for n := 3; n <= 12; n++ {
		for k := 1; k <= 5; k++ {
			if n > 10 && k > 4 {
				continue
			}
			want := brute(n, k)
			for _, p := range []uint64{998244353, 3, 5, 7, 2, 11, 13} {
				if got := CountMod(uint64(n), uint64(k), p); got != want%p {
					t.Fatalf("n=%d k=%d p=%d: got %d want %d (exact %d)", n, k, p, got, want%p, want)
				}
			}
		}
	}
}

func TestPrint(t *testing.T) {
	for _, c := range [][2]uint64{
		{1000000000000, 1000000000}, {1996488706, 3}, {998244353, 2}, {998244353, 5}, {998244353 * 1001, 7}, {998244353 * 1000, 123456789},
		{963761198400, 2}, {963761198400, 3}, {963761198400, 999999937}, {999999999989, 12345}, {549755813888, 4}, {999999999999, 998244353}, {999999999999, 998244354},
		{999999999998, 998244354}, {3, 1000000000}, {4, 1000000000}, {6, 3}, {100, 2}, {101, 2}, {30, 3}, {720720, 10}, {999999000001, 6}, {2 * 999999000001 % 1000000000000, 6}, {600851475143, 17},
	} {
		t.Logf("{%d, %d, %d},", c[0], c[1], Count(c[0], c[1]))
	}
}
