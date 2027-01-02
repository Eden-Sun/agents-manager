package claudechrome

import (
	"slices"
	"strings"
)

const (
	onFlag  = "--chrome"
	offFlag = "--no-chrome"
	envKey  = "CLAUDE_CODE_ENABLE_CFC"
)

func isFlag(a string) bool {
	return a == onFlag || a == offFlag || strings.HasPrefix(a, onFlag+"=") || strings.HasPrefix(a, offFlag+"=")
}

func guarded(a string) bool { return isFlag(a) || strings.Contains(a, envKey) }

func On(args []string) bool {
	for _, a := range slices.Backward(args) {
		if isFlag(a) {
			return a == onFlag
		}
	}
	return false
}

func Set(args []string, on bool) []string {
	out := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == onFlag || (on && isFlag(a)) })
	if on {
		return slices.Insert(out, 0, onFlag)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func Strip(args []string) []string { return slices.DeleteFunc(slices.Clone(args), isFlag) }

func Unchanged(before, after []string) bool {
	return slices.Equal(upToLastGuarded(before), upToLastGuarded(after))
}

func upToLastGuarded(args []string) []string {
	for i, a := range slices.Backward(args) {
		if guarded(a) {
			return args[:i+1]
		}
	}
	return nil
}

func Mentions(args []string, env map[string]string) bool {
	_, inEnv := env[envKey]
	return inEnv || slices.ContainsFunc(args, guarded)
}
