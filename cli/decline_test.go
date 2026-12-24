package cli

import (
	"os"
	"path/filepath"
	"slices"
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
		case "abandoned":
			l.Run, l.Result, l.Step = "end", "abandoned", ""
		case "ok", "end-failed", "end-parked", "interrupted":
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
		{"declined, then the run was parked and abandoned", []string{
			"0 start", "1 awaiting a", "2 failed a " + waiting, "2 end-failed", "3 decline a no",
			"4 resume", "5 parked w", "5 end-parked", "6 abandoned - ann called it off",
		}, "abandoned", "a", "ann called it off"},
		{"declined, then resumed, and another step said something", []string{
			"0 start", "1 awaiting a", "2 failed a " + waiting, "2 end-failed", "3 decline a no",
			"4 resume", "5 resumed x",
		}, "unfinished", "a", "no"},
		{"declined after the run was killed, then abandoned", []string{
			"0 start", "1 awaiting a", "3 decline a no", "4 abandoned - ann called it off",
		}, "abandoned", "a", "ann called it off"},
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

// An invocation from a machine whose clock is behind reads last in its log, with
// the earliest times on its lines. The log is no older for that: a limit and a
// period still find its runs, and the other logs'.
func TestRunsAfterAnInvocationFromAClockBehind(t *testing.T) {
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	line := func(d time.Duration, id, rest string) string {
		return `{"time":"` + ago(d) + `","run_id":"` + id + `",` + rest + `}`
	}
	start := func(d time.Duration, id string) string { return line(d, id, `"run":"start","user":"ann"`) }
	end := func(d time.Duration, id, result string) string {
		return line(d, id, `"run":"end","result":"`+result+`"`)
	}
	for _, slow := range []time.Duration{150 * time.Minute, 37 * time.Hour} {
		for name, later := range map[string][]string{
			"a resume":  {line(slow, "a", `"run":"start","resume":true,"user":"bob"`), end(slow, "a", "ok")},
			"a decline": {line(slow, "a", `"step":"s","result":"refused","error":"no","via":"confirm","user":"bob"`)},
		} {
			t.Run(name+", "+slow.String()+" behind", func(t *testing.T) {
				dir := t.TempDir()
				for log, lines := range map[string][]string{
					"old": slices.Concat([]string{
						start(3*time.Hour, "w"), end(3*time.Hour, "w", "ok"),
						start(time.Hour, "a"), line(time.Hour, "a", `"step":"c","result":"confirmed","kind":"manual"`), end(time.Hour, "a", "failed"),
					}, later),
					"other": {start(2*time.Hour, "x"), end(2*time.Hour, "x", "ok")},
				} {
					path := filepath.Join(dir, "s", "r", log, "audit.jsonl")
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				no := false
				for _, tt := range []struct {
					args []string
					want string
				}{
					{[]string{"runs", "--output", "json", "--limit", "1"}, "a"},
					{[]string{"runs", "export", "--output", "json", "--since", "24h"}, "a w x"},
				} {
					out, _, err := history(t, dir, &no, tt.args...)
					if err != nil {
						t.Fatal(err)
					}
					var ids []string
					for _, r := range jsonRuns(t, out) {
						ids = append(ids, r.ID)
					}
					slices.Sort(ids)
					if got := strings.Join(ids, " "); got != tt.want {
						t.Errorf("%v: runs %q, want %q", tt.args, got, tt.want)
					}
				}
				out, _, err := history(t, dir, &no, "runs", "report", "--output", "json", "--since", "24h")
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out, `"c"`) {
					t.Errorf("runs report --since doesn't count the confirmed step: %s", out)
				}
			})
		}
	}
}

// The newest run's lines can have another run's record between them, here a
// refusal while it ran: the log's age still comes from all of them.
func TestRunsSincePastAnotherRunsRecord(t *testing.T) {
	line := func(d time.Duration, id, rest string) string {
		return `{"time":"` + time.Now().Add(-d).UTC().Format(time.RFC3339) + `","run_id":"` + id + `",` + rest + "}\n"
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "s", "r", "x", "audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	log := line(3*time.Hour, "a", `"run":"start","user":"ann"`) +
		line(time.Hour, "a", `"run":"end","result":"failed"`) +
		line(150*time.Minute, "c", `"run":"refused","user":"carol","error":"not now"`) +
		line(37*time.Hour, "a", `"step":"s","result":"refused","error":"no","via":"confirm","user":"bob"`)
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	no := false
	out, _, err := history(t, dir, &no, "runs", "export", "--output", "json", "--since", "2h")
	if err != nil {
		t.Fatal(err)
	}
	if runs := jsonRuns(t, out); len(runs) != 1 || runs[0].ID != "a" {
		t.Errorf("runs export --since 2h: %s", out)
	}
}
