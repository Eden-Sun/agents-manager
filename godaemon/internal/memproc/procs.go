package memproc

func ParsePs(out string) []Proc { return parsePs(out) }

func ExeName(argv string) string { return exeName(argv) }

func ChildIndex(procs []Proc) map[int32][]int32 { return childIndex(procs) }
