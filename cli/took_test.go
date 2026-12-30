package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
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
	const (
		abandoned = `"run":"end","result":"abandoned","user":"ops"`
		awaits    = `"step":"go","result":"awaiting","user":"ops","kind":"gate","who":"lee"`
		byLee     = `"step":"go","user":"lee","kind":"gate","via":"confirm","result":`
	)
	type at struct {
		sec  int
		rest string
	}
	for name, c := range map[string]struct {
		lines   []at
		running bool
		want    string
	}{
		"one":                        {[]at{{0, tookStart}, {380, step}, {380, `"run":"end","result":"ok"`}}, false, "6m20s"},
		"under a second":             {[]at{{0, tookStart}, {0, step}, {0, `"run":"end","result":"ok"`}}, false, "under 1s"},
		"resumed at once":            {[]at{{0, tookStart}, {0, `"run":"end","result":"failed"`}, {0, tookResume}, {0, step}, {0, `"run":"end","result":"ok"`}}, false, "under 1s"},
		"gate":                       {[]at{{0, tookStart}, {137, step}, {380, gate}, {380, `"run":"end","result":"ok"`}}, false, "6m20s, 4m3s of it on gates and manual steps"},
		"yes is no wait":             {[]at{{0, tookStart}, {380, gate + `,"yes":true`}, {380, `"run":"end","result":"ok"`}}, false, "6m20s"},
		"resumed":                    {[]at{{0, tookStart}, {200, gate}, {200, `"run":"end","result":"failed"`}, {10800, tookResume}, {10852, step}, {10852, `"run":"end","result":"ok"`}}, false, "3h0m52s from first start to end, 4m12s of it in its 2 attempts"},
		"resumed, running":           {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}}, true, "5m52s from first start to its last line, 4m12s of it in its 2 attempts; still running"},
		"resumed, killed":            {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}}, false, "5m52s from first start to its last line, 4m12s of it in its 2 attempts"},
		"abandoned later":            {[]at{{0, tookStart}, {10, `"step":"job","result":"parked"`}, {10, `"run":"end","result":"parked"`}, {86400, `"run":"end","result":"abandoned","user":"ops"`}}, false, "10s"},
		"resumed, abandoned":         {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}, {352, `"run":"end","result":"failed"`}, {86400, `"run":"end","result":"abandoned","user":"ops"`}}, false, "5m52s from first start to end, 4m12s of it in its 2 attempts"},
		"killed, abandoned":          {[]at{{0, tookStart}, {252, `"step":"job","result":"parked"`}, {86400, abandoned}}, false, "at least 4m12s: no end was recorded"},
		"resumed, killed, abandoned": {[]at{{0, tookStart}, {200, `"run":"end","result":"failed"`}, {300, tookResume}, {352, step}, {86400, abandoned}}, false, "5m52s from first start to its last line, 4m12s of it in its 2 attempts"},
		// Lines another command added, later or from a computer whose clock is ahead.
		"killed, confirmed later":   {[]at{{0, tookStart}, {240, awaits}, {86640, byLee + `"confirmed"`}}, false, "at least 4m0s: no end was recorded"},
		"killed, declined later":    {[]at{{0, tookStart}, {2, awaits}, {98, byLee + `"refused"`}}, false, "at least 2s: no end was recorded"},
		"wait ran out, answered":    {[]at{{0, tookStart}, {10, awaits}, {3610, `"run":"end","result":"failed"`}, {18000, byLee + `"confirmed"`}}, false, "1h0m10s"},
		"wait ran out, declined":    {[]at{{0, tookStart}, {10, awaits}, {3610, `"run":"end","result":"failed"`}, {18000, byLee + `"refused"`}}, false, "1h0m10s"},
		"answered by a clock ahead": {[]at{{0, tookStart}, {10, step}, {10, awaits}, {670, byLee + `"confirmed"`}, {80, gate + `,"confirmed_by":"lee"`}, {80, `"run":"end","result":"ok"`}}, false, "1m20s, 1m10s of it on gates and manual steps"},
		"running":                   {[]at{{0, tookStart}, {252, step}}, true, "4m12s up to the last line written; still running"},
		"killed":                    {[]at{{0, tookStart}, {252, step}}, false, "at least 4m12s: no end was recorded"},
		"clock back":                {[]at{{60, tookStart}, {0, step}, {70, `"run":"end","result":"ok"`}}, false, ""},
		"refused":                   {[]at{{0, `"run":"refused","result":"failed","user":"ops"`}}, false, ""},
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
			if strings.Contains(c.lines[0].rest, "refused") && r.ElapsedSeconds != 0 {
				t.Errorf("a refused run has elapsed_seconds %v", r.ElapsedSeconds)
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
	var show, md, watch string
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
		watch = openedRun(t, dir)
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
	if want := "up to the last line written; still running"; !strings.Contains(watch, want) {
		t.Errorf("runs watch lacks %q:\n%s", want, watch)
	}
	if want := "| Took | under 1s: no end was recorded |"; !strings.Contains(md, want) {
		t.Errorf("the record lacks %q:\n%s", want, md)
	}
}

// A recovery time is judged by the run's own lines too: another person's clock
// can't turn "within" into "over".
func TestTookRecoveryIgnoresOthers(t *testing.T) {
	const start = tookStart + `,"recovery_time":"5m"`
	answer := rl(700, "abcdef12-0000", `"step":"go","user":"lee","kind":"gate","via":"confirm","result":"confirmed"`)
	for name, c := range map[string]struct {
		step    int // when the run wrote its step, after its start at 60
		end     int // and its end
		seconds float64
	}{
		"in order":                       {70, 140, 80},
		"the run's clock went back":      {0, 140, 80},
		"it went back for the last line": {140, 130, 80},
	} {
		t.Run(name, func(t *testing.T) {
			line := func(sec int, rest string) string { return rl(sec, "abcdef12-0000", rest) }
			dir := tookLog(t, line(60, start), line(c.step, `"step":"go","result":"confirmed","user":"ops","kind":"gate","confirmed_by":"lee"`),
				answer, line(c.end, `"run":"end","result":"ok"`))
			show, _, _, elapsed := tookShown(t, dir)
			list, _, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), "runs")
			if err != nil {
				t.Fatal(err)
			}
			if elapsed != c.seconds || !strings.Contains(show, "1m20s, within the recovery time of 5m") || !strings.Contains(list, "in 1m20s (target 5m)") {
				t.Errorf("elapsed_seconds %v, want %v:\n%s\n%s", elapsed, c.seconds, show, list)
			}
		})
	}
}

// openedRun is what runs watch shows of the newest run in dir, its lock probed.
func openedRun(t *testing.T, dir string) string {
	t.Helper()
	none := ""
	rd := &runReader{g: &globals{tool: "tool", config: &none, stateDir: &none}, st: store.Local(dir), q: runQuery{limit: 1},
		steps: map[string][]engine.Step{}, commands: map[string]string{}}
	got := rd.read(t.Context(), nil)
	if got.err != nil || len(got.list) != 1 {
		t.Fatalf("%v: %d runs", got.err, len(got.list))
	}
	v := &view{base: "tool", w: 120, h: 60}
	v.open = &got.list[0]
	body, _ := v.runLines(got.at)
	return strings.Join(body, "\n")
}

// A run that was killed holds no lock: it is not said to be running.
func TestTookKilledIsNotRunning(t *testing.T) {
	dir, fail := t.TempDir(), true
	if _, _, err := history(t, dir, &fail, "s", "r", "flaky"); err == nil {
		t.Fatal("the run didn't fail")
	}
	// Without its end line the log is that of a run killed there.
	logs, err := filepath.Glob(filepath.Join(dir, "s", "r", "flaky", "*", "audit.jsonl"))
	if err != nil || len(logs) != 1 {
		t.Fatal(logs, err)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(strings.TrimSuffix(string(data), "\n"), "\n")
	if err := os.WriteFile(logs[0], []byte(strings.Join(lines[:len(lines)-1], "")), 0o600); err != nil {
		t.Fatal(err)
	}
	list, _, err := history(t, dir, &fail, "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var r runInfo
	if err := json.Unmarshal([]byte(list), &r); err != nil {
		t.Fatal(err)
	}
	// Only a run that can be resumed could be said to hold its lock.
	if r.Result != "unfinished" || !r.Resumable {
		t.Fatalf("not a killed run: %s", list)
	}
	show, _, err := history(t, dir, &fail, "runs", "show", r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for what, out := range map[string]string{"runs show": show, "runs watch": openedRun(t, dir)} {
		if !strings.Contains(out, "no end was recorded") || strings.Contains(out, "still running") {
			t.Errorf("%s of a killed run:\n%s", what, out)
		}
	}
}
