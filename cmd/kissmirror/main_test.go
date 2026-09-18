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
