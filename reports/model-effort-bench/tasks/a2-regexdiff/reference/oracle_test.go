package regexdiff

import (
	"fmt"
	"math/rand"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

type memoKey struct {
	n    *ast
	i, j int
}

func matches(t *ast, s string) bool {
	return match(t, s, 0, len(s), map[memoKey]bool{})
}

func match(t *ast, s string, i, j int, memo map[memoKey]bool) bool {
	key := memoKey{t, i, j}
	if v, ok := memo[key]; ok {
		return v
	}
	var out bool
	switch t.op {
	case 'c':
		out = j == i+1 && t.mask>>(s[i]-'a')&1 == 1
	case '|':
		for _, k := range t.kids {
			out = out || match(k, s, i, j, memo)
		}
	case '&':
		out = true
		for _, k := range t.kids {
			out = out && match(k, s, i, j, memo)
		}
	case '!':
		out = !match(t.kids[0], s, i, j, memo)
	case '.':
		reach := map[int]bool{i: true}
		for _, k := range t.kids {
			next := map[int]bool{}
			for p := range reach {
				for q := p; q <= j; q++ {
					if match(k, s, p, q, memo) {
						next[q] = true
					}
				}
			}
			reach = next
		}
		out = reach[j]
	case 'r':
		limit := t.min + (j - i) + 1
		if t.max >= 0 && t.max < limit {
			limit = t.max
		}
		reach := map[int]bool{i: true}
		for n := 0; n <= limit; n++ {
			if n >= t.min && reach[j] {
				out = true
				break
			}
			next := map[int]bool{}
			for p := range reach {
				for q := p; q <= j; q++ {
					if match(t.kids[0], s, p, q, memo) {
						next[q] = true
					}
				}
			}
			reach = next
		}
	}
	memo[key] = out
	return out
}

func bruteWitness(a, b *ast, letters string, maxLen int) (string, bool) {
	level := []string{""}
	for l := 0; l <= maxLen; l++ {
		var next []string
		for _, s := range level {
			if matches(a, s) != matches(b, s) {
				return s, true
			}
			if l < maxLen {
				for _, c := range letters {
					next = append(next, s+string(c))
				}
			}
		}
		level = next
	}
	return "", false
}

func gen(r *rand.Rand, depth int, ext bool) string {
	atom := func() string {
		switch r.Intn(12) {
		case 0:
			return "."
		case 1:
			return "[ab]"
		case 2:
			return "[^a]"
		case 3:
			return "[^ab]"
		case 4:
			return "[a-b]"
		case 5, 6, 7:
			return "b"
		}
		return "a"
	}
	if depth <= 0 {
		return atom()
	}
	item := func() string {
		var s string
		if r.Intn(3) == 0 {
			s = atom()
		} else {
			s = "(" + gen(r, depth-1, ext) + ")"
		}
		switch r.Intn(9) {
		case 0:
			s += "*"
		case 1:
			s += "+"
		case 2:
			s += "?"
		case 3:
			m := r.Intn(3)
			s += fmt.Sprintf("{%d,%d}", m, m+r.Intn(3))
		case 4:
			s += fmt.Sprintf("{%d}", r.Intn(4))
		case 5:
			s += fmt.Sprintf("{%d,}", r.Intn(3))
		}
		if ext && r.Intn(6) == 0 {
			s = "!" + s
		}
		return s
	}
	concat := func() string {
		var sb strings.Builder
		for n := r.Intn(3); n >= 0; n-- {
			sb.WriteString(item())
		}
		if r.Intn(15) == 0 {
			return ""
		}
		return sb.String()
	}
	inter := func() string {
		s := concat()
		if ext && r.Intn(5) == 0 {
			s += "&" + concat()
		}
		return s
	}
	s := inter()
	for r.Intn(3) == 0 {
		s += "|" + inter()
	}
	return s
}

func TestParserAndOracleAgreeWithGoRegexp(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 3000; n++ {
		pat := gen(r, 2, false)
		re, err := regexp.Compile("^(?:" + pat + ")$")
		if err != nil {
			continue
		}
		tree := parse(pat)
		for k := 0; k < 40; k++ {
			var sb strings.Builder
			for l := r.Intn(7); l > 0; l-- {
				sb.WriteByte("abcz"[r.Intn(4)])
			}
			if s := sb.String(); matches(tree, s) != re.MatchString(s) {
				t.Fatalf("%q on %q: oracle %v, regexp %v", pat, s, matches(tree, s), re.MatchString(s))
			}
		}
	}
}

func TestReferenceAgreesWithBruteForce(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	differ, skipped := 0, 0
	for n := 0; n < 6000; n++ {
		a, b := gen(r, 2, true), gen(r, 2, true)
		if r.Intn(4) == 0 {
			b = a
			if r.Intn(2) == 0 {
				b = "(" + a + ")|" + gen(r, 1, true)
			}
		}
		nodeBudget = 20000
		got, d := Distinguish(a, b)
		nodeBudget = 0
		if gaveUp {
			skipped++
			continue
		}
		ta, tb := parse(a), parse(b)
		const maxLen = 5
		want, wd := bruteWitness(ta, tb, "abc", maxLen)
		switch {
		case wd && (!d || got != want):
			t.Fatalf("%q vs %q: reference %q %v, brute %q", a, b, got, d, want)
		case !wd && d && len(got) <= maxLen:
			t.Fatalf("%q vs %q: reference %q but brute finds none", a, b, got)
		case !wd && d && matches(ta, got) == matches(tb, got):
			t.Fatalf("%q vs %q: reference witness %q does not distinguish", a, b, got)
		}
		if d {
			differ++
		}
	}
	t.Logf("differ in %d of 6000, skipped %d", differ, skipped)
}

var curated = [][2]string{
	{"a", "a"}, {"", "()"}, {"a*", "a+"}, {"(a|b)*", "(a*b*)*"}, {"[a-c]+", "(a|b|c)(a|b|c)*"}, {".", "[a-y]"}, {"[^a]", "[b-z]"},
	{"a{2,4}", "aa|aaa|aaaa"}, {"a{0,20}", "a{0,19}"}, {"(a|b)*a(a|b){10}", "(a|b)*a(a|b){11}"}, {"!(a*)", ".*[b-z].*"}, {"!a", ".*"},
	{"(a|b)*&!(.*aa.*)", "(b|ab)*(a|)"}, {".*a.*&.*b.*", ".*(a.*b|b.*a).*"}, {"!(.*)", "a&b"}, {"a|b&c", "a|(b&c)"}, {"a|b&c", "(a|b)&c"},
	{"!ab", "(!a)b"}, {"!ab", "!(ab)"}, {"!a*", "!(a*)"}, {"!a*", "(!a)*"}, {"(!a)*", "!a"}, {"!!a", "a"}, {"(aa)*&(aaa)*", "(a{6})*"},
	{"(a{4})*&(a{6})*", "(a{12})*"}, {"(a{4})*&(a{6})*", "(a{24})*"}, {"(a{20}){20}", "(a{20}){19}"},
	{"!((a|b)*a(a|b){9})&(a|b)*", "(a|b){0,9}|(a|b)*b(a|b){9}"}, {"!((a|b)*a(a|b){9})&(a|b)*", "(a|b){0,8}|(a|b)*b(a|b){9}"},
	{"(.{3})*&!((.{5})*)", "(.{3})*"}, {"((a|b){7})*&((a|b){5})*", "((a|b){35})*|(a|b){70}a"}, {"a{3,}", "aaa+"}, {"a{3,}", "aa+"},
	{"(a|)b", "a?b"}, {"(|a)(|b)", "a?b?"}, {"a{0}", ""}, {"(ab){0}c", "c"}, {"[^a-y]", "z"}, {"[a-cx-z]", "[abcxyz]"}, {"[a-cx-z]", "[abcyz]"},
	{"x*&y*", ""}, {"x+&y+", "!(.*)"}, {".*&!(.*z.*)", "[a-y]*"}, {"!(.*z.*)&!(.*y.*)", "[a-x]*"}, {"!(.*z.*)&!(.*y.*)", "[a-w]*"},
	{"(a*b*)*c", "(a|b)*c"}, {"(ab|a)(c|bc)", "abc|abbc"}, {"(ab|a)(c|bc)", "abc|abbc|ac"}, {"(a|ab)(c|bcd)", "(a|ab)(c|bcd)|abc"},
	{"!(a|b)&.", "[c-z]"}, {"!(a|b)&.{2}", "..&!(a|b)"}, {"(!(a+))+", ".*"}, {"(!(a+))+", "!(a+)"}, {"(!(a*))*", "(!(a*))?"}, {"(!(a*))*", "!(a+)"},
	{"((a|b)(a|b))*&!((a|b)*bb(a|b)*)", "((a|ba)(a|b))*&!((a|b)*bb(a|b)*)"}, {"(a?){20}", "a{0,20}"}, {"(a?){20}a{20}", "a{20,40}"}, {"(a?){20}a{20}", "a{20,39}"},
	{"(a|b)*abb(a|b)*&(a|b)*bba(a|b)*", "(a|b)*(abb(a|b)*bba|bba(a|b)*abb|abba|bbabb)(a|b)*"}, {"(a{2,3}){3,4}", "a{6,12}"}, {"(a{3}|a{5}){1,6}", "a{3}|a{5}|a{6}|a{8,30}"},
	{"(a{3}|a{5}){1,6}", "a{3}|a{5}|a{6}|a{8,29}"}, {"!(a{3}|a{5})*", "a|aa|aaaa|a{7}"}, {"!((a{3}|a{5})*)&a*", "a|aa|aaaa|a{7}"},
	{"(a|b)*&!(.*a.*a.*a.*)&!(.*b.*b.*b.*)", "(a|b){0,4}&!(.*a.*a.*a.*)&!(.*b.*b.*b.*)"}, {"(a|b)*&!(.*a.*a.*a.*)&!(.*b.*b.*b.*)", "(a|b){0,3}"},
	{"((a|b){3})*&!(.*aaa.*)&.*b{4}.*b{4}.*", "((a|b){3})*&!(.*aaa.*)&.*b{4}.*b{5}.*"}, {"(ba*){3}&!(.*aa.*)", "b(a?b){2}a?"}, {"q{2}(q{3})*|(q{3})*", "q{2}(q{3})*|(q{3})*|q{16}"},
	{"q{2}(q{3})*|(q{3})*", "!(q(q{3})*)&q*"}, {"(.*a.{6}&.*b.{5})|c", "c"}, {"(.*a.{6}&.*b.{6})|c", "c"}, {"(a|b|c)*&!(.*(ab|bc|ca).*)", "c*b*a*|b*a*c*|a*c*b*"},
	{"(a|b|c)*&!(.*(ab|bc|ca).*)", "(c*b*a*|b*a*c*|a*c*b*)|(a+c+b+a+|b+a+c+b+|c+b+a+c+)(a|b|c)*"},
}

func TestEmitTable(t *testing.T) {
	out := os.Getenv("TABLE_OUT")
	if out == "" {
		t.Skip()
	}
	var sb strings.Builder
	emit := func(a, b string, limit int) {
		nodeBudget = limit
		start := time.Now()
		w, d := Distinguish(a, b)
		nodeBudget = 0
		if gaveUp {
			return
		}
		t.Logf("%-50q %-50q %q %v nodes=%d derivs=%d %s", a, b, w, d, lastNodes, lastStates, time.Since(start).Round(time.Millisecond))
		fmt.Fprintf(&sb, "\t{%q, %q, %q, %v},\n", a, b, w, d)
	}
	for _, c := range curated {
		emit(c[0], c[1], 0)
	}
	r := rand.New(rand.NewSource(7))
	for n := 0; n < 160; n++ {
		a, b := gen(r, 2, true), gen(r, 2, true)
		if n%4 == 0 {
			b = "(" + a + ")|" + gen(r, 1, true)
		}
		emit(a, b, 3000)
	}
	if err := os.WriteFile(out, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
