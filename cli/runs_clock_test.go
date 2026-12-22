package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// clockLine is an audit line at clock on 2026-05-01.
func clockLine(clock, id, rest string) string {
	return fmt.Sprintf(`{"time":"2026-05-01T%sZ","run_id":%q,%s}`, clock, id, rest)
}

// A computer's clock can step back while a run is going, or between a run and
// its resume. The lines are still in the order they were written, and that
// order says how the run ended.
func TestRunsAfterTheClockStepsBack(t *testing.T) {
	start := `"run":"start","user":"ops","reason":"first","recovery_time":"5m"`
	tests := []struct {
		name  string
		lines []string
		want  string // result, failed step, error, user, reason, started, ended
		show  []string
	}{
		{"before the end line", []string{
			clockLine("10:00:00", "r", start),
			clockLine("10:00:01", "r", `"step":"a","result":"applied"`),
			clockLine("09:59:59.89", "r", `"run":"end","result":"ok"`),
		}, "ok,,,ops,first,10:00:00,10:00:01", []string{"started", "applied", "ended"}},
		{"before the end line, with no step", []string{
			clockLine("10:00:00", "r", start),
			clockLine("09:00:00", "r", `"run":"end","result":"ok"`),
		}, "ok,,,ops,first,10:00:00,10:00:00", []string{"started", "ended"}},
		{"before a step's line", []string{
			clockLine("10:00:00", "r", start),
			clockLine("09:00:00", "r", `"step":"a","result":"failed","error":"boom"`),
			clockLine("09:00:01", "r", `"run":"end","result":"failed"`),
		}, "failed,a,boom,ops,first,10:00:00,10:00:00", []string{"started", "failed", "ended"}},
		{"between a run and its resume", []string{
			clockLine("10:00:00", "r", start),
			clockLine("10:00:01", "r", `"step":"a","result":"failed","error":"boom"`),
			clockLine("10:00:02", "r", `"run":"end","result":"failed"`),
			clockLine("09:00:00", "r", `"run":"start","resume":true,"user":"other","reason":"again"`),
			clockLine("09:00:01", "r", `"step":"a","result":"applied"`),
			clockLine("09:00:02", "r", `"run":"end","result":"ok"`),
		}, "ok,,,ops,first,10:00:00,10:00:02", []string{"started", "failed", "ended", "resumed", "applied", "ended"}},
		{"a parked run", []string{
			clockLine("10:00:00", "r", start),
			clockLine("09:00:00", "r", `"step":"soak","result":"parked","due":"2026-05-02T10:00:00Z"`),
			clockLine("09:00:00", "r", `"run":"end","result":"parked"`),
		}, "parked,,,ops,first,10:00:00,10:00:00", []string{"started", "parked", "ended"}},
		{"another person's line between the run's", []string{
			clockLine("10:00:00", "r", start),
			clockLine("10:00:01", "x", `"run":"refused","result":"refused","user":"eve"`),
			clockLine("09:00:00", "r", `"run":"end","result":"ok"`),
		}, "ok,,,ops,first,10:00:00,10:00:00", []string{"started", "ended"}},
		// An S3 store keeps what another person's confirm writes in an object of
		// its own, which reads after the whole run: only its time places it.
		{"an answer kept beside the run", []string{
			clockLine("10:00:00", "r", start),
			clockLine("10:00:01", "r", `"step":"go","result":"awaiting"`),
			clockLine("10:00:05", "r", `"step":"go","result":"applied"`),
			clockLine("10:00:06", "r", `"run":"end","result":"ok"`),
			clockLine("10:00:03", "r", `"step":"go","result":"confirmed","user":"bob","via":"confirm"`),
		}, "ok,,,ops,first,10:00:00,10:00:06", []string{"started", "awaiting", "confirmed", "applied", "ended"}},
		// The other person's own clock is behind: the answer's time is before
		// its question, or before the run, and it still comes after them.
		{"an answer stamped before its question", []string{
			clockLine("10:00:00", "r", start),
			clockLine("10:00:05", "r", `"step":"go","result":"awaiting"`),
			clockLine("10:00:03", "r", `"step":"go","result":"confirmed","user":"bob","via":"confirm"`),
			clockLine("10:00:06", "r", `"step":"go","result":"applied"`),
			clockLine("10:00:07", "r", `"run":"end","result":"ok"`),
		}, "ok,,,ops,first,10:00:00,10:00:07", []string{"started", "awaiting", "confirmed", "applied", "ended"}},
		{"an answer stamped before the run", []string{
			clockLine("10:00:00", "r", start),
			clockLine("09:00:00", "r", `"step":"go","result":"confirmed","user":"bob","via":"confirm"`),
			clockLine("10:00:01", "r", `"step":"go","result":"applied"`),
			clockLine("10:00:02", "r", `"run":"end","result":"ok"`),
		}, "ok,,,ops,first,10:00:00,10:00:02", []string{"started", "confirmed", "applied", "ended"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeAudit(t, dir, tt.lines...)
			no := false
			runs := func(args ...string) string {
				t.Helper()
				out, errOut, err := history(t, dir, &no, args...)
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, errOut)
				}
				return out
			}
			for _, args := range [][]string{{"runs", "--output", "json"}, {"runs", "show", "r", "--output", "json"}} {
				all := jsonRuns(t, runs(args...))
				i := slices.IndexFunc(all, func(r runInfo) bool { return r.ID == "r" })
				r := all[i]
				got := strings.Join([]string{r.Result, r.FailedStep, r.Error, r.User, r.Reason,
					r.Started.Format("15:04:05"), r.Ended.Format("15:04:05")}, ",")
				if got != tt.want {
					t.Errorf("%v: %s, want %s", args, got, tt.want)
				}
				if r.ElapsedSeconds < 0 || r.ElapsedSeconds != r.Ended.Sub(r.Started).Seconds() {
					t.Errorf("%v: %v seconds from %v to %v", args, r.ElapsedSeconds, r.Started, r.Ended)
				}
			}
			result, _, _ := strings.Cut(tt.want, ",")
			if list := runs("runs"); strings.Contains(list, "unfinished") || !strings.Contains(list, result) {
				t.Errorf("runs:\n%s", list)
			}
			_, steps, _ := strings.Cut(runs("runs", "show", "r"), "steps:\n")
			var verbs []string
			for l := range strings.Lines(steps) {
				verbs = append(verbs, strings.Fields(l)[1])
			}
			if !slices.Equal(verbs, tt.show) {
				t.Errorf("runs show: %v, want %v\n%s", verbs, tt.show, steps)
			}
		})
	}
}

// A record says nothing of how long a step took when the clock went back
// during it.
func TestRecordAfterTheClockStepsBack(t *testing.T) {
	dir := t.TempDir()
	writeAudit(t, dir,
		clockLine("10:00:00", "r", `"run":"start","user":"ops"`),
		clockLine("09:00:00", "r", `"step":"a","result":"applied"`),
		clockLine("09:00:07", "r", `"step":"b","result":"applied"`),
		clockLine("09:00:08", "r", `"run":"end","result":"ok"`))
	no := false
	out, _, err := history(t, dir, &no, "runs", "show", "r", "--output", "markdown")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| 09:00:00 | `a` | done |  |", "| 09:00:07 | `b` | done | 7s |", "| Result | `ok` |"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}
