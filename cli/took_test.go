package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/engine"
)

// tookLog writes a run whose lines are at the given seconds after reportT.
func tookLog(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	writeLog(t, dir, "s/r/ship", reportT, lines...)
	return dir
}

// tookShown is what runs show, the change record, runs watch and elapsed_seconds say of
// the run abcdef12.
func tookShown(t *testing.T, dir string) (show, md string, watch []string, elapsed float64) {
	t.Helper()
	run := func(args ...string) string {
		out, errOut, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), append([]string{"runs", "show", "abcdef12"}, args...)...)
		if err != nil || errOut != "" {
			t.Fatalf("%v\n%s\n%s", err, errOut, out)
		}
		return out
	}
	var r runInfo
	if err := json.Unmarshal([]byte(run("--output", "json")), &r); err != nil {
		t.Fatal(err)
	}
	r.hasStart = true
	v := &view{base: "tool", w: 120, h: 60}
	v.open = &watched{r: &r}
	body, _ := v.runLines(r.Ended)
	return run(), run("--output", "markdown"), body, r.ElapsedSeconds
}

const (
	tookStart  = `"run":"start","user":"ops"`
	tookResume = `"run":"start","resume":true,"user":"ops"`
)

func TestTookAgrees(t *testing.T) {
	line := func(sec int, rest string) string { return rl(sec, "abcdef12-0000", rest) }
	dir := tookLog(t,
		line(0, tookStart),
		line(10, `"step":"build","result":"applied"`),
		line(20, `"step":"upload","result":"retrying","attempt":1`),
		line(130, `"step":"upload","result":"applied","attempt":2`),
		line(373, `"step":"go-live","result":"confirmed","user":"lead","kind":"gate"`),
		line(374, `"step":"job","result":"parked","due":"2026-03-01T11:00:00Z"`),
		line(374, `"run":"end","result":"parked"`),
		line(3600, tookResume),
		line(3600, `"step":"build","result":"resumed"`),
		line(3630, `"step":"job","result":"waited","checks":2,"waited":"30s"`),
		// The clock steps back before this line: no time for it.
		line(3620, `"step":"notify","result":"applied"`),
		line(3625, `"step":"tidy","result":"applied"`),
		line(3640, `"run":"end","result":"ok"`))
	show, md, watch, elapsed := tookShown(t, dir)
	screen := strings.Join(watch, "\n")

	// A clock that stepped back gives the run no total anywhere.
	if elapsed != 0 || strings.Contains(show, "\ntook ") || strings.Contains(md, "\n| Took | ") || strings.Contains(screen, "  took ") {
		t.Errorf("a total for a run whose clock stepped back: %v\n%s\n%s\n%s", elapsed, show, md, screen)
	}
	for step, want := range map[string]struct{ show, md, watch string }{
		"build":   {"applied     build (took 10s)", "| done | 10s |", "10s"},
		"upload":  {"applied     upload (attempt 2) (took 2m0s)", "| done (attempt 2) | 2m0s |", "2m0s"},
		"go-live": {"confirmed   go-live (lead) (4m3s to answer)", "| confirmed | 4m3s |", "4m3s"},
		"job":     {"waited      job (after 30s, 2 checks)\n", "(30s, 2 checks) | 30s |", "31s"},
		"notify":  {"applied     notify\n", "| `notify` | done |  |", ""},
		"tidy":    {"applied     tidy (took 5s)", "| done | 5s |", "5s"},
	} {
		if !strings.Contains(show, want.show) {
			t.Errorf("runs show lacks %q:\n%s", want.show, show)
		}
		if !strings.Contains(md, want.md) {
			t.Errorf("the record lacks %q:\n%s", want.md, md)
		}
		found := false
		for _, l := range watch {
			if f := strings.Fields(strings.TrimPrefix(l, "> ")); len(f) > 2 && f[0] == step {
				found = true
				got := ""
				if f[2] != f[len(f)-1] && strings.HasSuffix(f[2], "s") {
					got = f[2]
				}
				if got != want.watch {
					t.Errorf("watch says %s took %q, want %q:\n%s", step, got, want.watch, l)
				}
			}
		}
		if !found {
			t.Errorf("watch has no row for %s:\n%s", step, screen)
		}
	}
}

func TestTookWords(t *testing.T) {
	const step = `"step":"build","result":"applied"`
	gate := `"step":"go","result":"confirmed","user":"ops","kind":"gate"`
	type at struct {
		sec  int
		rest string
	}
	for name, c := range map[string]struct {
		lines   []at
		running bool
		want    string
	}{
		"one":                {[]at{{0, tookStart}, {380, step}, {380, `"run":"end","result":"ok"`}}, false, "6m20s"},
		"under a second":     {[]at{{0, tookStart}, {0, step}, {0, `"run":"end","result":"ok"`}}, false, "under 1s"},
		"resumed at once":    {[]at{{0, tookStart}, {0, `"run":"end","result":"failed"`}, {0, tookResume}, {0, step}, {0, `"run":"end","result":"ok"`}}, false, "under 1s"},
		"gate":               {[]at{{0, tookStart}, {137, step}, {380, gate}, {380, `"run":"end","result":"ok"`}}, false, "6m20s, 4m3s of it on gates and manual steps"},
		"yes is no wait":     {[]at{{0, tookStart}, {380, gate + `,"yes":true`}, {380, `"run":"end","result":"ok"`}}, false, "6m20s"},
		"resumed":            {[]at{{0, tookStart}, {200, gate}, {200, `"run":"end","result":"failed"`}, {10800, tookResume}, {10852, step}, {10852, `"run":"end","result":"ok"`}}, false, "3h0m52s from first start to end, 4m12s of it in its 2 attempts"},
		"resumed, running":   {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}}, true, "5m52s from first start to its last line, 4m12s of it in its 2 attempts; still running"},
		"resumed, killed":    {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}}, false, "5m52s from first start to its last line, 4m12s of it in its 2 attempts"},
		"abandoned later":    {[]at{{0, tookStart}, {10, `"step":"job","result":"parked"`}, {10, `"run":"end","result":"parked"`}, {86400, `"run":"end","result":"abandoned","user":"ops"`}}, false, "24h0m0s"},
		"resumed, abandoned": {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}, {352, `"run":"end","result":"failed"`}, {86400, `"run":"end","result":"abandoned","user":"ops"`}}, false, "24h0m0s from first start to end, 4m12s of it in its 2 attempts"},
		"running":            {[]at{{0, tookStart}, {252, step}}, true, "4m12s up to the last line written; still running"},
		"killed":             {[]at{{0, tookStart}, {252, step}}, false, "at least 4m12s: no end was recorded"},
		"clock back":         {[]at{{60, tookStart}, {0, step}, {70, `"run":"end","result":"ok"`}}, false, ""},
		"refused":            {[]at{{0, `"run":"refused","result":"failed","user":"ops"`}}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var lines []string
			for _, l := range c.lines {
				lines = append(lines, rl(l.sec, "abcdef12-0000", l.rest))
			}
			dir := tookLog(t, lines...)
			out, _, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), "runs", "show", "abcdef12", "--output", "json")
			if err != nil {
				t.Fatal(err)
			}
			var r runInfo
			if err := json.Unmarshal([]byte(out), &r); err != nil {
				t.Fatal(err)
			}
			r.hasStart = !strings.Contains(c.lines[0].rest, "refused")
			if got := r.tookWords(c.running); got != c.want {
				t.Errorf("took %q, want %q", got, c.want)
			}
			// No lock is held on a written log, so what the three show is the case not running.
			if !c.running && c.want != "" {
				show, md, watch, _ := tookShown(t, dir)
				if !strings.Contains(show, "took     "+c.want+"\n") || !strings.Contains(md, "| Took | "+c.want+" |") ||
					!strings.Contains(strings.Join(watch, "\n")+"\n", "  took "+c.want+"\n") {
					t.Errorf("want %q in all three:\n%s\n%s\n%s", c.want, show, md, strings.Join(watch, "\n"))
				}
			}
			// elapsed_seconds is the first number of the words.
			if c.want != "" && !strings.HasPrefix(c.want, "under") {
				first := strings.Fields(strings.TrimPrefix(c.want, "at least "))[0]
				if want := timeText(r.ElapsedSeconds); strings.TrimRight(first, ",:") != want {
					t.Errorf("elapsed_seconds is %s, the words say %s", want, first)
				}
			}
		})
	}
}

func TestTookToAnswer(t *testing.T) {
	for _, c := range []struct {
		line auditLine
		d    time.Duration
		want string
	}{
		{auditLine{Kind: "manual", Result: "confirmed"}, time.Minute, " (1m0s to answer)"},
		{auditLine{Kind: "gate", Result: "refused"}, time.Minute, " (1m0s to answer)"},
		{auditLine{Kind: "gate", Result: "failed"}, time.Minute, " (took 1m0s)"},
		{auditLine{Result: "applied", ConfirmedBy: "lee"}, time.Minute, " (took 1m0s, the wait for lee included)"},
		{auditLine{Result: "applied"}, time.Second - 1, ""},
		{auditLine{Result: "applied"}, noTime, ""},
	} {
		if got := stepTook(c.line, c.d); got != c.want {
			t.Errorf("%s: %q, want %q", fmt.Sprintf("%+v", c.line), got, c.want)
		}
	}
}

// "still running" is said only by what looked at the run's lock: runs show does, the
// change record doesn't.
func TestTookStillRunning(t *testing.T) {
	dir := t.TempDir()
	var show, md string
	var systems []System
	look := func() {
		run := func(args ...string) string {
			out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), args...)
			if err != nil {
				t.Error(err)
			}
			return out
		}
		var r runInfo
		if err := json.Unmarshal([]byte(run("runs", "--output", "json")), &r); err != nil {
			t.Error(err)
			return
		}
		show, md = run("runs", "show", r.ID), run("runs", "show", r.ID, "--output", "md")
	}
	systems = []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "go", Steps: []engine.Step{&fakeStep{name: "look", onApply: look}},
	}}}}}}
	if _, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "go"); err != nil {
		t.Fatal(err)
	}
	if want := "up to the last line written; still running\n"; !strings.Contains(show, want) {
		t.Errorf("runs show lacks %q:\n%s", want, show)
	}
	if want := "| Took | under 1s: no end was recorded |"; !strings.Contains(md, want) {
		t.Errorf("the record lacks %q:\n%s", want, md)
	}
}
