package bracelet

import "math/big"

const P = 998244353

func Count(n, k uint64) uint64 { return CountMod(n, k, P) }

func CountMod(n, k, p uint64) uint64 {
	bn := new(big.Int).SetUint64(n)
	m := new(big.Int).Mul(big.NewInt(2), bn)
	m.Mul(m, new(big.Int).SetUint64(p))
	km1 := new(big.Int).SetUint64(k - 1)
	type pf struct{ p, e uint64 }
	var fs []pf
	rest := n
	for q := uint64(2); q*q <= rest; q++ {
		if rest%q == 0 {
			f := pf{q, 0}
			for rest%q == 0 {
				rest /= q
				f.e++
			}
			fs = append(fs, f)
		}
	}
	if rest > 1 {
		fs = append(fs, pf{rest, 1})
	}
	sum := new(big.Int)
	var walk func(i int, g, phi uint64)
	walk = func(i int, g, phi uint64) {
		if i == len(fs) {
			d := n / g
			term := new(big.Int).Exp(km1, new(big.Int).SetUint64(d), m)
			if d%2 == 0 {
				term.Add(term, km1)
			} else {
				term.Sub(term, km1)
			}
			term.Mul(term, new(big.Int).SetUint64(phi))
			sum.Add(sum, term)
			sum.Mod(sum, m)
			return
		}
		walk(i+1, g, phi)
		pw, ph := fs[i].p, fs[i].p-1
		for e := uint64(1); e <= fs[i].e; e++ {
			walk(i+1, g*pw, phi*ph)
			pw *= fs[i].p
			ph *= fs[i].p
		}
	}
	walk(0, 1, 1)
	if n%2 == 0 {
		term := new(big.Int).Exp(km1, new(big.Int).SetUint64(n/2), m)
		term.Mul(term, new(big.Int).SetUint64(k))
		term.Mul(term, new(big.Int).SetUint64(n/2))
		sum.Add(sum, term)
		sum.Mod(sum, m)
	}
	q, r := new(big.Int).QuoRem(sum, new(big.Int).Mul(big.NewInt(2), bn), new(big.Int))
	if r.Sign() != 0 {
		panic("not divisible")
	}
	return q.Mod(q, new(big.Int).SetUint64(p)).Uint64()
}
