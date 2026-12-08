//go:build !linux && !darwin

package rustio

func unknownErrnoMsg(n string) string {
	return "Unknown error " + n
}
