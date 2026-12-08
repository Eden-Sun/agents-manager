//go:build linux

package rustio

func unknownErrnoMsg(n string) string {
	switch n {
	case "0":
		return "Success"
	case "133":
		return "Memory page has hardware error"
	default:
		return "Unknown error " + n
	}
}
