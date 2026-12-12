package baseline

import "syscall"

func ctimeNanos(st *syscall.Stat_t) int64 { return st.Ctimespec.Sec*1_000_000_000 + st.Ctimespec.Nsec }
