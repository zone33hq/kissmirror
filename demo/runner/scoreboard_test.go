package main

import (
	"strings"
	"testing"
)

func TestRenderScoreboardComplete(t *testing.T) {
	golden(t, "scoreboard-full.golden", RenderScoreboard(sampleSummary()))
}

// A run cut short in Act 2 by a failed job: the failure says so, the act that
// did not run is a column of dashes, and the Docker Hub line has no "after".
func TestRenderScoreboardPartial(t *testing.T) {
	s := sampleSummary()
	s.Complete = false
	s.Failure = "act 2: raw failed"
	s.Acts = s.Acts[:2]
	s.Acts[1].Rows[2].OK = false
	s.Acts[1].Rows[2].UpstreamBytes = 1_234
	s.Acts[1].Rows[2].Results = results("error", 1)
	s.Coming = nil
	golden(t, "scoreboard-partial.golden", RenderScoreboard(s))
}

// A warm act that asked for less than the cold act fetched is printed as a
// warning under the board, in the words of Honest.
func TestRenderScoreboardDishonest(t *testing.T) {
	s := sampleSummary()
	s.Acts[1].Rows[1].Results = results("hit", 150)
	out := RenderScoreboard(s)
	v := s.Honest()
	if len(v) != 1 || !strings.Contains(out, v[0]) {
		t.Errorf("the violation %q is not on the board:\n%s", v, out)
	}
	// Floored, never rounded up: 277 hits of 278 requests is not 100 %.
	s = sampleSummary()
	s.Acts[1].Rows[0].Results = results("hit", 64, "miss", 1)
	if out := RenderScoreboard(s); !strings.Contains(out, " 99 %") {
		t.Errorf("a near-perfect act rounded up:\n%s", out)
	}
}

// D5: the jobs of an act run side by side, so the total row is the act's own
// wall time (ActSummary.Seconds), never the sum of the rows: 102 + 58 + 21
// seconds of cold builds took 1m44s, not 3m02s.
func TestRenderScoreboardTotalIsWallTime(t *testing.T) {
	out := RenderScoreboard(sampleSummary())
	var total string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "total") {
			total = l
		}
	}
	if f := strings.Fields(total); len(f) < 4 || f[1] != "1m44s" || f[2] != "9s" || f[3] != "10s" {
		t.Errorf("total row = %q, want the acts' wall times 1m44s 9s 10s", total)
	}
}

// A preflight failure leaves no act: the board is the reason and the
// coming-next line.
func TestRenderScoreboardNoActs(t *testing.T) {
	s := Summary{Version: 1, Mode: "full", Failure: "preflight: Docker Hub pull budget is 2, the oci workload needs 6",
		Coming: []string{"npm", "apt"}}
	want := "  Run stopped early: preflight: Docker Hub pull budget is 2, the oci workload needs 6\n\n  npm · apt — coming next\n"
	if got := RenderScoreboard(s); got != want {
		t.Errorf("RenderScoreboard =\n%q\nwant\n%q", got, want)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{1, "1 B"},
		{999, "999 B"},
		{1000, "1.0 kB"},
		{1_234, "1.2 kB"},
		{9_949, "9.9 kB"},
		{9_950, "10 kB"},
		{99_500, "100 kB"},
		{999_499, "999 kB"},
		{999_500, "1.0 MB"},
		{3_400_000, "3.4 MB"},
		{612_000_000, "612 MB"},
		{870_400_000, "870 MB"},
		{1_500_000_000, "1.5 GB"},
		{2_000_000_000_000, "2.0 TB"},
		{-5, "0 B"},
	}
	for _, c := range cases {
		if got := HumanBytes(c.n); got != c.want {
			t.Errorf("HumanBytes(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestFormatSeconds(t *testing.T) {
	cases := []struct {
		s    float64
		want string
	}{
		{0, "0s"},
		{0.4, "0s"},
		{0.6, "1s"},
		{58.2, "58s"},
		{59.6, "1m00s"},
		{102.4, "1m42s"},
		{3599.4, "59m59s"},
		{3600, "1h00m"},
		{7384, "2h03m"},
	}
	for _, c := range cases {
		if got := formatSeconds(c.s); got != c.want {
			t.Errorf("formatSeconds(%v) = %q, want %q", c.s, got, c.want)
		}
	}
}
