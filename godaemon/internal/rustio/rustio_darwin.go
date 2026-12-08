//go:build darwin

package rustio

func unknownErrnoMsg(n string) string {
	if n == "0" {
		return "Undefined error: 0"
	}
	return "Unknown error: " + n
}
