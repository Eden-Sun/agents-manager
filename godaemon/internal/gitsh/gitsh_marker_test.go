package gitsh

import "testing"

func TestParseRemoteOutputTakesTheLastMarkerAndStripsIt(t *testing.T) {
	body, code := ParseRemoteOutput("# branch.head main\n__am_rc=9\nfile.txt\n__am_rc=0\n")
	if code != 0 || body != "# branch.head main\n__am_rc=9\nfile.txt\n" {
		t.Fatalf("body = %q, code = %d; want the body before the last marker and code 0", body, code)
	}
}

func TestParseRemoteOutputWithoutAMarkerReportsNoExitCode(t *testing.T) {
	const raw = "# branch.head main\n"
	body, code := ParseRemoteOutput(raw)
	if code != -1 || body != raw {
		t.Fatalf("body = %q, code = %d; want the raw output and code -1, never an invented 0", body, code)
	}
}

func TestParseRemoteOutputRejectsAMalformedCode(t *testing.T) {
	body, code := ParseRemoteOutput("out\n__am_rc=\n")
	if code != -1 || body != "out\n" {
		t.Fatalf("body = %q, code = %d; want body before the marker and code -1", body, code)
	}
	if _, code := ParseRemoteOutput("__am_rc=abc\n"); code != -1 {
		t.Fatalf("non-numeric code = %d, want -1", code)
	}
}

func TestParseRemoteOutputKeepsAGitExitCodeIntact(t *testing.T) {
	if _, code := ParseRemoteOutput("fatal: not a git repository\n__am_rc=128\n"); code != 128 {
		t.Fatalf("code = %d, want git's own exit status 128", code)
	}
}
