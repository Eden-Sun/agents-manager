You are working in a small Go module (module name `bench`, standard library only). Work directly in this directory: do not look outside it and do not use the network.

Implement the function described below in the file that already holds its stub; keep the package name and the signature. When you stop, the result is graded automatically with go build, go vet and tests you cannot see.

Implement `func Count(n, k uint64) uint64` in package `bracelet` (bracelet/bracelet.go).

A bracelet is a closed ring of n beads; each bead has one of k colours. Two bracelets are the same if one can be turned into the other by rotating the ring, flipping it over, or both. Count the distinct bracelets in which no two neighbouring beads have the same colour (the ring is closed, so the first and the last bead are neighbours too). Return the count modulo 998244353.

Limits: 3 <= n <= 10^12 and 1 <= k <= 10^9. Each call must finish within 2 seconds.

Examples: Count(3, 3) = 1, Count(4, 2) = 1, Count(6, 3) = 13.
