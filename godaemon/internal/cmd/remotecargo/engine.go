package remotecargo

import "strings"

type Engine int

const (
	EngineCargo Engine = iota
	EngineBlaze
)

const blazeArgsUnsupportedMessage = "remote Blaze supports only safe cargo check/test commands"

func parseEngine(s string) (Engine, bool) {
	switch s {
	case "cargo":
		return EngineCargo, true
	case "blaze":
		return EngineBlaze, true
	}
	return 0, false
}

func ensureEngineEnabled(engine Engine, args []string) (string, bool) {
	switch engine {
	case EngineCargo:
		return "", true
	case EngineBlaze:
		if EligibleWithEngine(args, engine) {
			return "", true
		}
		return blazeArgsUnsupportedMessage, false
	}
	return blazeArgsUnsupportedMessage, false
}

func EligibleWithEngine(args []string, engine Engine) bool {
	if engine == EngineCargo {
		return eligibleCargo(args)
	}
	if !eligibleCargo(args) {
		return false
	}
	i := skipGlobalFlags(args)
	if i >= len(args) {
		return false
	}
	var sub string
	switch args[i] {
	case "c", "check":
		sub = "check"
	case "t", "test":
		sub = "test"
	default:
		return false
	}
	return blazeOptionsSafe(args[i+1:], sub)
}

func skipGlobalFlags(args []string) int {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case isGlobalQuietFlag(a):
			i++
		case a == "--color":
			i += 2
		case strings.HasPrefix(a, "--color="):
			i++
		default:
			return i
		}
	}
	return i
}

func isGlobalQuietFlag(a string) bool {
	switch a {
	case "-v", "-vv", "--verbose", "-q", "--quiet", "--locked":
		return true
	}
	return false
}

var blazeForbiddenExact = map[string]bool{
	"-C": true, "--config": true, "--target-dir": true, "--target": true, "--release": true, "-r": true,
	"--profile": true, "--manifest-path": true, "--offline": true, "--frozen": true, "-Z": true, "-j": true, "--jobs": true,
}

var blazeForbiddenPrefixes = []string{"-Z", "--target-dir=", "--target=", "--profile=", "--manifest-path=", "--config=", "--jobs="}

var blazeValueFlags = map[string]bool{
	"-p": true, "--package": true, "--exclude": true, "--features": true, "--bin": true, "--example": true,
	"--test": true, "--bench": true, "--message-format": true, "--color": true,
}

var blazeNoValueFlags = map[string]bool{
	"--workspace": true, "--all": true, "--all-targets": true, "--all-features": true, "--no-default-features": true,
	"--lib": true, "--bins": true, "--examples": true, "--tests": true, "--benches": true, "--no-deps": true,
	"--keep-going": true, "--no-run": true, "--no-fail-fast": true, "--doc": true, "--show-output": true,
	"--ignored": true, "--include-ignored": true, "-v": true, "-vv": true, "--verbose": true, "-q": true,
	"--quiet": true, "--locked": true,
}

var blazeValuePrefixes = []string{
	"--package=", "--exclude=", "--features=", "--bin=", "--example=", "--test=", "--bench=", "--message-format=", "--color=",
}

func blazeOptionsSafe(rest []string, sub string) bool {
	afterSeparator, separatorArgs, needsValue := false, false, false
	for _, arg := range rest {
		if afterSeparator {
			separatorArgs = true
			continue
		}
		if arg == "--" {
			afterSeparator = true
			continue
		}
		if needsValue {
			if strings.HasPrefix(arg, "-") {
				return false
			}
			needsValue = false
			continue
		}
		if strings.HasPrefix(arg, "+") || blazeForbiddenExact[arg] || hasAnyPrefix(arg, blazeForbiddenPrefixes) {
			return false
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		switch {
		case blazeValueFlags[arg]:
			needsValue = true
		case blazeNoValueFlags[arg]:
		case strings.HasPrefix(arg, "-p") && len(arg) > 2:
		case hasAnyPrefix(arg, blazeValuePrefixes):
		default:
			return false
		}
	}
	return !needsValue && !(sub == "check" && separatorArgs)
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func eligibleCargo(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--target-dir" || strings.HasPrefix(a, "--target-dir=") || a == "--config" || strings.HasPrefix(a, "--config=") {
			return false
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case isGlobalQuietFlag(a):
		case a == "--color":
			i++
		case strings.HasPrefix(a, "--color="):
		case a == "c", a == "check", a == "t", a == "test":
			return true
		case a == "clippy":
			for _, b := range args[i+1:] {
				if b == "--" {
					return true
				}
				if b == "--fix" {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	return false
}

var exactBlockingEnv = map[string]bool{
	"RUSTFLAGS": true, "RUSTDOCFLAGS": true, "CARGO_ENCODED_RUSTFLAGS": true, "CARGO_ENCODED_RUSTDOCFLAGS": true,
	"CARGO_TARGET_DIR": true, "CARGO_BUILD_TARGET_DIR": true, "CARGO_BUILD_BUILD_DIR": true, "CARGO_BUILD_TARGET": true,
	"CARGO_BUILD_RUSTFLAGS": true, "CARGO_BUILD_RUSTDOCFLAGS": true, "CARGO_INCREMENTAL": true,
}

func EnvBlockingOffload(env []string) string {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if v == "" {
			continue
		}
		if exactBlockingEnv[k] || strings.HasPrefix(k, "CARGO_PROFILE_") || strings.HasPrefix(k, "CARGO_FEATURE_") ||
			(strings.HasPrefix(k, "CARGO_TARGET_") && strings.HasSuffix(k, "_RUSTFLAGS")) {
			return k
		}
	}
	return ""
}
