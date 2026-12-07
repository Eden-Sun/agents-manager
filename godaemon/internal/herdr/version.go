package herdr

import (
	"strconv"
	"strings"
)

type VersionSummary struct {
	ServerVersion     *string `json:"server_version"`
	Protocol          *uint32 `json:"protocol"`
	ProtocolSupported *bool   `json:"protocol_supported"`
	CLIVersion        *string `json:"cli_version"`
	Mismatch          bool    `json:"mismatch"`
}

func parseVersion(s string) ([]uint64, bool) {
	tok := strings.Fields(s)
	if len(tok) == 0 {
		return nil, false
	}
	t := strings.TrimPrefix(strings.Trim(tok[0], "[]"), "v")
	parts := strings.Split(t, ".")
	nums := make([]uint64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, false
		}
		nums = append(nums, n)
	}
	return nums, true
}

func versionString(s string) (string, bool) {
	parts, ok := parseVersion(s)
	if !ok {
		return "", false
	}
	out := make([]string, len(parts))
	for i, n := range parts {
		out[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(out, "."), true
}

func CLIVersionString(line string) (string, bool) {
	for _, t := range strings.Fields(line) {
		if !strings.Contains(t, ".") {
			continue
		}
		if v, ok := versionString(t); ok {
			return v, true
		}
	}
	return "", false
}

func strPtr(s string) *string {
	return &s
}

func Summary(server *Pong, cli *string) VersionSummary {
	var out VersionSummary
	if server != nil {
		v, ok := CLIVersionString(server.Version)
		if !ok {
			v = strings.TrimSpace(server.Version)
		}
		if v != "" {
			out.ServerVersion = strPtr(v)
		}
		proto := server.Protocol
		out.Protocol = &proto
		supported := ProtocolSupported(proto)
		out.ProtocolSupported = &supported
	}
	if cli != nil {
		if v, ok := CLIVersionString(*cli); ok {
			out.CLIVersion = strPtr(v)
		}
	}
	out.Mismatch = out.ServerVersion != nil && out.CLIVersion != nil && *out.ServerVersion != *out.CLIVersion
	return out
}
