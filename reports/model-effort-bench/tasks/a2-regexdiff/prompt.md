You are working in a small Go module (module name `bench`, standard library only). Work directly in this directory: do not look outside it and do not use the network.

Implement the function described below in the file that already holds its stub; keep the package name and the signature. When you stop, the result is graded automatically with go build, go vet and tests you cannot see.

Implement `func Distinguish(a, b string) (witness string, differ bool)` in package `regexdiff` (regexdiff/regexdiff.go).

a and b are patterns in the language below. A pattern matches a string when it matches the whole string. Strings consist of the lower-case letters a to z only. If some string is matched by exactly one of the two patterns, return the shortest such string and true; among the shortest, return the one that comes first in dictionary order (a < b < ... < z). The witness may be the empty string. If the two patterns match exactly the same strings, return "" and false.

Pattern language (inputs are always valid):

    expr   := inter ( '|' inter )*          either
    inter  := concat ( '&' concat )*        both: the string must match every operand
    concat := item*                         one after another; an empty concat matches only the empty string
    item   := '!' item | atom quant?
    quant  := '*' | '+' | '?' | '{' m '}' | '{' m ',' '}' | '{' m ',' n '}'
    atom   := letter | '.' | '[' '^'? range+ ']' | '(' expr ')'
    range  := letter | letter '-' letter

- `|` binds loosest, then `&`, then concatenation. Operands of `|` and `&` may be empty.
- `!x` matches every string of letters a to z that x does not match. It applies to the one item after it, including that item's quantifier: `!a*b` means `(!(a*))b`, and `!ab` means `(!a)b`.
- A quantifier applies to the atom before it; an atom has at most one quantifier. `{m}` is exactly m times, `{m,}` is m or more, `{m,n}` is m to n times, with 0 <= m <= n <= 100.
- `.` is any one letter a to z. `[...]` is one letter out of the listed letters and ranges; `[^...]` is one letter a to z that is not listed.
- `()` and the empty pattern match only the empty string.

Limits: each pattern is at most 300 characters. The hidden tests hold a few hundred pattern pairs, some with witnesses hundreds of letters long, and the whole set must finish within 60 seconds.

Examples: Distinguish("a*", "a+") = "", true. Distinguish("!a", ".*") = "a", true. Distinguish("(!a)*", "!a") = "", false. Distinguish("a|b&c", "(a|b)&c") = "a", true. Distinguish("[a-cx-z]", "[abcyz]") = "x", true.
