package cli

import (
	"strings"
	"testing"
	"time"
)

// What a run's result, failed step and error are when someone else declined a
// step of it, whatever the times on the lines say. The lines are in the order
// they are read in.
func TestADeclineByConfirm(t *testing.T) {
	const waiting = "waiting for bob"
	// Each line is "minute kind [step [error]]".
	line := func(s string) auditLine {
		f := strings.SplitN(s, " ", 4)
		minute, err := time.ParseDuration(f[0] + "m")
		if err != nil {
			t.Fatal(err)
		}
		l := auditLine{Time: time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC).Add(minute), RunID: "r"}
		if len(f) > 2 {
			l.Step = f[2]
		}
		if len(f) > 3 {
			l.Error = f[3]
		}
		switch f[1] {
		case "start":
			l.Run = "start"
		case "resume":
			l.Run, l.Resume = "start", true
		case "ok", "end-failed", "interrupted":
			l.Run, l.Result = "end", strings.TrimPrefix(f[1], "end-")
		case "decline":
			l.Result, l.Via = "refused", "confirm"
		case "yes":
			l.Result, l.Via = "confirmed", "confirm"
		default:
			l.Result = f[1]
		}
		return l
	}
	for _, tt := range []struct {
		name                 string
		lines                []string
		result, failed, text string
	}{
		{"after the run gave up", []string{
			"0 start", "1 awaiting a", "2 failed a " + waiting, "2 end-failed", "3 decline a no",
		}, "failed", "a", "no"},
		{"after it gave up, by a clock behind", []string{
			"0 start", "1 awaiting a", "3 failed a " + waiting, "3 end-failed", "2 decline a no",
		}, "failed", "a", "no"},
		{"taken by the waiting run", []string{
			"0 start", "1 awaiting a", "3 refused a declined by bob: no", "3 end-failed", "2 decline a no",
		}, "failed", "a", "declined by bob: no"},
		{"declined, asked again, declined again", []string{
			"0 start", "1 awaiting a", "3 refused a declined by bob: first", "3 end-failed", "2 decline a first",
			"4 resume", "5 awaiting a", "6 failed a " + waiting, "6 end-failed", "7 decline a second",
		}, "failed", "a", "second"},
		{"declined, asked again, no answer yet", []string{
			"0 start", "1 awaiting a", "3 refused a declined by bob: first", "3 end-failed", "2 decline a first",
			"4 resume", "5 awaiting a", "6 failed a " + waiting, "6 end-failed",
		}, "failed", "a", waiting},
		{"confirmed, then a late decline", []string{
			"0 start", "1 awaiting a", "3 confirmed a", "4 applied a", "5 ok", "2 yes a", "2 decline a no",
		}, "ok", "", ""},
		{"a confirmation after it gave up", []string{
			"0 start", "1 awaiting a", "2 failed a " + waiting, "2 end-failed", "3 yes a",
		}, "failed", "a", waiting},
		{"confirmed, then a late decline, in a run killed after", []string{
			"0 start", "1 awaiting a", "3 confirmed a", "4 applied a", "5 decline a no",
		}, "unfinished", "", ""},
		{"another step failed while this one was waiting", []string{
			"0 start", "1 awaiting a", "2 failed b disk full", "2 end-failed", "3 decline a no",
		}, "failed", "b", "disk full"},
		{"a failure at another step", []string{
			"0 start", "1 awaiting a", "2 failed a " + waiting, "2 end-failed", "3 decline a no",
			"4 resume", "5 applied a", "6 failed b disk full", "6 end-failed",
		}, "failed", "b", "disk full"},
		{"the step failed for itself in a later invocation", []string{
			"0 start", "1 awaiting a", "2 failed a " + waiting, "2 end-failed", "3 decline a no",
			"4 resume", "5 failed a disk full", "6 end-failed",
		}, "failed", "a", "disk full"},
		{"killed while waiting, then declined", []string{
			"0 start", "1 awaiting a", "3 decline a no",
		}, "unfinished", "a", "no"},
		{"interrupted while waiting, then declined", []string{
			"0 start", "1 awaiting a", "2 failed a interrupted", "2 interrupted", "3 decline a no",
		}, "interrupted", "a", "no"},
		{"declined, then interrupted before it looked", []string{
			"0 start", "1 awaiting a", "2 decline a no", "3 failed a interrupted", "3 interrupted",
		}, "interrupted", "a", "interrupted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &runInfo{ID: "r"}
			for _, s := range tt.lines {
				r.Lines = append(r.Lines, line(s))
			}
			r.finish()
			if r.Result != tt.result || r.FailedStep != tt.failed || r.Error != tt.text {
				t.Errorf("result %q, failed step %q, error %q; want %q, %q, %q", r.Result, r.FailedStep, r.Error, tt.result, tt.failed, tt.text)
			}
		})
	}
}

// Another run's line between a run's lines, a decline by a clock a day behind,
// and a limit that stops the listing early: the run is judged once, with its
// lines in the order they are read.
func TestADeclineOfARunWhoseLinesAreSplit(t *testing.T) {
	dir := t.TempDir()
	writeAudit(t, dir,
		`{"time":"2026-05-01T10:00:00Z","run_id":"parked","run":"start","user":"carol"}`,
		`{"time":"2026-05-01T10:00:01Z","run_id":"parked","step":"a","result":"awaiting"}`,
		`{"time":"2026-05-01T10:00:02Z","run_id":"parked","step":"a","result":"failed","error":"waiting for bob"}`,
		`{"time":"2026-05-01T10:00:03Z","run_id":"parked","run":"end","result":"failed"}`,
		`{"time":"2026-04-30T10:00:00Z","run_id":"other","run":"refused","result":"refused","user":"mallory","error":"not allowed"}`,
		`{"time":"2026-05-03T10:00:00Z","run_id":"parked","run":"start","resume":true,"user":"carol"}`,
		`{"time":"2026-05-03T10:00:01Z","run_id":"parked","step":"a","result":"awaiting"}`,
		`{"time":"2026-05-03T10:00:02Z","run_id":"parked","step":"a","result":"failed","error":"waiting for bob"}`,
		`{"time":"2026-05-03T10:00:03Z","run_id":"parked","run":"end","result":"failed"}`,
		`{"time":"2026-05-02T09:00:00Z","run_id":"parked","step":"a","result":"refused","error":"wrong night","via":"confirm","user":"bob"}`,
	)
	no := false
	out, _, err := history(t, dir, &no, "runs", "--output", "json", "--limit", "1")
	if err != nil {
		t.Fatal(err)
	}
	got := jsonRuns(t, out)
	if len(got) != 1 || got[0].ID != "parked" || got[0].Result != "failed" || got[0].FailedStep != "a" || got[0].Error != "wrong night" {
		t.Errorf("runs: %+v", got)
	}
}
