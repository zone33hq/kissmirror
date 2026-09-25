package main

import (
	"bytes"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// playAct drives a UI through what the runner does in a run of two acts:
// banner, preflight notes, progress, one failure with its log tail.
func playAct(ui UI) {
	ui.Banner("http://localhost:8080/", "quick")
	ui.Note("preflight: KissMirror dev answers, 3 formats served, 3 workloads")
	jobs := []string{"oci", "pypi", "raw"}

	ui.ActStart("cold", jobs)
	ui.JobProgress("oci", 500*time.Millisecond, 0)
	ui.JobProgress("pypi", 500*time.Millisecond, 1_200_000)
	ui.JobProgress("raw", 500*time.Millisecond, 3_400_000)
	ui.JobDone("raw", true, false, 2100*time.Millisecond, nil, "out/logs/cold-raw.log")
	ui.JobProgress("oci", time.Second, 25_000_000)
	ui.JobProgress("pypi", time.Second, 187_000_000)
	ui.JobDone("pypi", true, true, 58*time.Second, nil, "out/logs/cold-pypi.log")
	ui.JobDone("oci", true, false, 102*time.Second, nil, "out/logs/cold-oci.log")
	ui.ActDone("cold", 102*time.Second)

	ui.Note("disconnected KissMirror from the internet")
	ui.ActStart("cut", jobs)
	ui.JobProgress("oci", 500*time.Millisecond, 0)
	ui.JobDone("oci", false, false, 3*time.Second,
		[]string{"#5 ERROR: failed to resolve source metadata", "error: exit code 1"}, "out/logs/cut-oci.log")
	ui.JobProgress("pypi", time.Second, 0)
	ui.Note("a note while jobs run goes above them")
	ui.JobDone("pypi", true, false, 6*time.Second, nil, "out/logs/cut-pypi.log")
	ui.JobDone("raw", true, false, 2*time.Second, nil, "out/logs/cut-raw.log")
	ui.ActDone("cut", 6*time.Second)
	ui.Note("reconnected KissMirror to the internet")
}

// Without a terminal, one line per event and not one escape: this is what a
// CI log and the live test read.
func TestPlainUI(t *testing.T) {
	var out bytes.Buffer
	ui := NewUI(&out, false)
	playAct(ui)
	s := sampleSummary()
	s.Acts = s.Acts[:1]
	ui.Final(s)

	if strings.ContainsRune(out.String(), '\x1b') {
		t.Errorf("the plain UI wrote an escape:\n%q", out.String())
	}
	golden(t, "ui-plain.golden", out.String())
}

// The terminal UI is checked on the screen it leaves, through a terminal
// emulator that knows the four controls the UI uses; and at one moment in
// the middle, while jobs run, since that is what the audience watches.
func TestTTYUI(t *testing.T) {
	var out bytes.Buffer
	ui := NewUI(&out, true)
	ui.Banner("http://localhost:8080/", "full")
	ui.ActStart("warm", []string{"oci", "pypi"})
	ui.JobProgress("oci", 1500*time.Millisecond, 0)
	ui.JobProgress("oci", 2*time.Second, 0)
	ui.JobProgress("pypi", 2*time.Second, 1_000)
	mid := emulate(t, out.String())
	wantMid := []string{
		"KissMirror demo — dashboard: http://localhost:8080/",
		"",
		"Act 2  warm cache",
		"  ⠹ oci      2s   0 B from internet",
		"  ⠙ pypi     2s   1.0 kB from internet",
	}
	if !equalLines(mid, wantMid) {
		t.Errorf("screen while jobs run:\n%s\nwant:\n%s", strings.Join(mid, "\n"), strings.Join(wantMid, "\n"))
	}

	out.Reset()
	ui = NewUI(&out, true)
	playAct(ui)
	s := sampleSummary()
	s.Acts = s.Acts[:1]
	ui.Final(s)
	golden(t, "ui-tty.golden", strings.Join(emulate(t, out.String()), "\n")+"\n")
}

// The runner calls JobProgress from a ticker and JobDone from each build's
// goroutine; the UI must take them in any order at once (run with -race).
func TestUIConcurrent(t *testing.T) {
	for _, tty := range []bool{false, true} {
		var out bytes.Buffer
		ui := NewUI(&out, tty)
		jobs := []string{"a", "b", "c", "d"}
		ui.ActStart("cold", jobs)
		var wg sync.WaitGroup
		for _, j := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 50 {
					ui.JobProgress(j, time.Duration(i)*500*time.Millisecond, int64(i*1000))
				}
				ui.Note("note from " + j)
				ui.JobDone(j, true, false, time.Second, nil, "")
			}()
		}
		wg.Wait()
		ui.ActDone("cold", time.Second)
		if tty {
			screen := strings.Join(emulate(t, out.String()), "\n")
			for _, j := range jobs {
				if !strings.Contains(screen, "✓ "+j+" ") {
					t.Errorf("job %s is not done on the screen:\n%s", j, screen)
				}
			}
		}
	}
}

// An unknown job, progress outside an act, and a second ActStart without an
// ActDone are ignored or start over; none of them panics or corrupts the
// screen.
func TestTTYUIOddCalls(t *testing.T) {
	var out bytes.Buffer
	ui := NewUI(&out, true)
	ui.JobProgress("ghost", time.Second, 1)
	ui.JobDone("ghost", true, false, time.Second, nil, "")
	ui.ActStart("cold", []string{"a"})
	ui.JobProgress("ghost", time.Second, 1)
	ui.ActStart("warm", []string{"b"})
	ui.JobDone("b", true, false, time.Second, nil, "")
	ui.ActDone("warm", time.Second)
	got := emulate(t, out.String())
	want := []string{"", "Act 1  cold cache", "  ⠋ a     0s   0 B from internet", "", "Act 2  warm cache", "  ✓ b     1s", "  done in 1s"}
	if !equalLines(got, want) {
		t.Errorf("screen:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func equalLines(a, b []string) bool {
	return strings.Join(a, "\n") == strings.Join(b, "\n")
}

// emulate plays a byte stream on an unbounded screen and returns its lines,
// right-trimmed, with the trailing empty ones dropped. It knows what the UI
// writes: printable runes, \n (as a terminal with onlcr, which moves to
// column 0), \r, and the CSI sequences A (cursor up), K (2: clear the line),
// J (0: clear to the end of the screen) and m (colours, which it drops). Any
// other escape fails the test, so that the UI cannot start relying on one
// without this emulator learning it.
func emulate(t *testing.T, stream string) []string {
	t.Helper()
	var screen [][]rune
	row, col := 0, 0
	line := func() []rune {
		for len(screen) <= row {
			screen = append(screen, nil)
		}
		return screen[row]
	}
	rs := []rune(stream)
	for i := 0; i < len(rs); i++ {
		switch c := rs[i]; c {
		case '\n':
			row, col = row+1, 0
		case '\r':
			col = 0
		case '\x1b':
			if i+1 >= len(rs) || rs[i+1] != '[' {
				t.Fatalf("a lone escape at %d in %q", i, stream)
			}
			j := i + 2
			for j < len(rs) && (rs[j] >= '0' && rs[j] <= '9' || rs[j] == ';') {
				j++
			}
			if j >= len(rs) {
				t.Fatalf("an unterminated escape at %d in %q", i, stream)
			}
			arg := string(rs[i+2 : j])
			switch rs[j] {
			case 'A':
				n := 1
				if arg != "" {
					n, _ = strconv.Atoi(arg)
				}
				row = max(0, row-n)
			case 'K':
				if arg != "2" {
					t.Fatalf("CSI %sK: only 2K is expected", arg)
				}
				line()
				screen[row] = nil
			case 'J':
				if arg != "" && arg != "0" {
					t.Fatalf("CSI %sJ: only J is expected", arg)
				}
				l := line()
				if col < len(l) {
					screen[row] = l[:col]
				}
				screen = screen[:row+1]
			case 'm':
			default:
				t.Fatalf("an escape the emulator does not know: %q", string(rs[i:j+1]))
			}
			i = j
		default:
			l := line()
			for len(l) < col {
				l = append(l, ' ')
			}
			if col < len(l) {
				l[col] = c
			} else {
				l = append(l, c)
			}
			screen[row] = l
			col++
		}
	}
	out := make([]string, len(screen))
	for i, l := range screen {
		out[i] = strings.TrimRight(string(l), " ")
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// The emulator itself, on the controls it claims to know.
func TestEmulate(t *testing.T) {
	got := emulate(t, "one\ntwo\nthree\n\x1b[2A\r\x1b[2KTWO\n\x1b[1mbold\x1b[0m\x1b[J\nlast")
	want := []string{"one", "TWO", "bold", "last"}
	if !equalLines(got, want) {
		t.Errorf("emulate = %q, want %q", got, want)
	}
}
