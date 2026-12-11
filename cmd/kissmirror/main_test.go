package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCLI(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersion(t *testing.T) {
	code, out, _ := runCLI("version")
	if code != 0 || out != "kissmirror dev\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestUnknownCommand(t *testing.T) {
	code, _, errs := runCLI("frobnicate")
	if code != 2 || !strings.Contains(errs, `unknown command "frobnicate"`) {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestNoArgumentsPrintsUsage(t *testing.T) {
	code, _, errs := runCLI()
	if code != 2 || !strings.Contains(errs, "version") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestHelpExitsZero(t *testing.T) {
	code, out, _ := runCLI("help")
	if code != 0 || !strings.Contains(out, "Commands:") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

// Every summary starts in the same column, past the longest command name.
func TestHelpAlignsTheSummaries(t *testing.T) {
	_, out, _ := runCLI("help")
	col := -1
	for line := range strings.SplitSeq(out, "\n") {
		if !strings.HasPrefix(line, "  ") {
			continue
		}
		name, rest, _ := strings.Cut(strings.TrimPrefix(line, "  "), " ")
		at := len(line) - len(strings.TrimLeft(rest, " "))
		if col == -1 {
			col = at
		} else if at != col {
			t.Errorf("%s: summary at column %d, the first at %d:\n%s", name, at, col, out)
		}
	}
}
