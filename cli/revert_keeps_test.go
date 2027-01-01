package cli

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

const sureConfig = `{"targets": {"sure": {"settings": {"host": "db.sure"}, "confirm": true}}}`

// A revert of a failed run that stops at the target's question leaves the run
// to be resumed, or reverted later; the note that it can't be is said by the
// revert that goes on.
func TestARevertStoppedAtTheTargetsQuestionLeavesTheRun(t *testing.T) {
	const note = "can't be resumed"
	for _, tc := range []struct {
		name, in string
		code     int
		extra    []string
	}{
		{"answered no", "no\n", ExitFailed, nil},
		{"not answered", "", ExitFailed, nil},
		{"no terminal", "", ExitNeedsPerson, []string{"--non-interactive"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRevCtx(t)
			c.cfg = writeConfig(t, sureConfig)
			c.tool.c.applyErr = errors.New("boom")
			out, errOut, err := c.run("--target", "sure", "s", "r", "ship", "--yes", "--output", "json")
			wantCode(t, err, ExitFailed, "boom")
			id := runIDOf(t, out)
			revert := append([]string{"--target", "sure", "s", "r", "ship", "--revert", id}, tc.extra...)
			c.in = tc.in
			out, errOut, err = c.run(revert...)
			wantCode(t, err, tc.code, "")
			if strings.Contains(out+errOut, note) || c.tool.ua.applies+c.tool.ub.applies != 0 {
				t.Fatalf("the revert stopped at its question:\n%s\n%s", out, errOut)
			}
			// The revert has no state to resume, and says what to run.
			_, _, err = c.run(append(revert, "--resume")...)
			wantCode(t, err, ExitUsage, "--revert "+id+", without --resume")

			// A later revert goes on, and says the note.
			c2 := *c
			c2.in = "yes\n"
			c.tool.c.applyErr = nil
			c.in = ""
			c.mustRun("--target", "sure", "s", "r", "ship", "--resume", "--yes")
			if c.tool.a.applies != 1 || c.tool.b.applies != 1 || c.tool.c.applies != 2 {
				t.Errorf("resume: a %d, b %d, c %d applies", c.tool.a.applies, c.tool.b.applies, c.tool.c.applies)
			}
			out, errOut, err = c2.run("--target", "sure", "s", "r", "ship", "--revert", id)
			if err != nil || c.tool.ua.applies != 1 {
				t.Fatalf("revert after: %v\n%s\n%s", err, out, errOut)
			}
		})
	}
}

// The same for the question about newer changes.
func TestARevertStoppedAtTheNewerChangesLeavesTheRun(t *testing.T) {
	w := newNewerWorld(t)
	forward := []string{"s", "r", "roll-and-check", "--service", "checkout", "--good", "v41", "--yes", "--output", "json"}
	w.flaky = true
	out, _, err := w.exec("", forward...)
	wantCode(t, err, ExitFailed, "smoke test failed")
	id := runIDOf(t, out)
	w.rollback("checkout", "v40")
	out, errOut, err := w.exec("", "s", "r", "roll-and-check", "--service", "checkout", "--good", "v41", "--revert", id, "--non-interactive")
	wantCode(t, err, ExitNeedsPerson, "")
	if strings.Contains(out+errOut, "can't be resumed") {
		t.Errorf("stopped at its question:\n%s\n%s", out, errOut)
	}
	w.flaky = false
	if _, errOut, err = w.exec("", append(forward, "--resume")...); err != nil {
		t.Fatalf("resume: %v\n%s", err, errOut)
	}
}

// A newer run that failed before it changed anything is not in the way of a
// revert of an older one, and keeps its resume when that revert is declined.
func TestADeclinedRevertOfAnOlderRunLeavesTheNewerOne(t *testing.T) {
	c := newRevCtx(t)
	c.cfg = writeConfig(t, sureConfig)
	run := func(in string, args ...string) (string, string, error) {
		t.Helper()
		c.in = in
		return c.run(append([]string{"--target", "sure", "s", "r", "ship", "--output", "json"}, args...)...)
	}
	out, _, err := run("", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	old := runIDOf(t, out)
	c.tool.a.done, c.tool.a.applyErr = false, errors.New("boom")
	_, _, err = run("", "--yes")
	wantCode(t, err, ExitFailed, "boom")
	_, _, err = run("no\n", "--revert", old)
	wantCode(t, err, ExitFailed, "not confirmed")
	c.tool.a.applyErr = nil
	if out, errOut, err := run("", "--resume", "--yes"); err != nil {
		t.Fatalf("resume of the newer run: %v\n%s\n%s", err, out, errOut)
	}
}

// An undo that --undo-on-failure starts and that stops at a manual step says
// what can be typed, and it works.
func TestUndoOnFailureStoppedAtAManualStep(t *testing.T) {
	c := newRevCtx(t)
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
	c.tool.b.applyErr = errors.New("boom")
	out, _, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--undo-on-failure", "--non-interactive", "--output", "json")
	wantCode(t, err, ExitNeedsPerson, "it stopped before it changed anything, so resume the run, or undo it with --revert ")
	if strings.Contains(err.Error(), "--resume") {
		t.Errorf("the undo has no state to resume: %v", err)
	}
	id := runIDOf(t, out)
	c.tool.b.applyErr = nil
	c.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--resume")
	if c.tool.a.applies != 1 || c.tool.c.applies != 1 {
		t.Errorf("resume of %s: a %d, c %d applies", id, c.tool.a.applies, c.tool.c.applies)
	}
}

// A plan of a revert is applied with the revert's own state from the start, so
// apply --resume goes on after a manual undo that couldn't be asked, and the
// note is true there.
func TestAnAppliedRevertPlanReplacesTheStateAtOnce(t *testing.T) {
	c := newRevCtx(t)
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
	c.tool.c.applyErr = errors.New("boom")
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	id := c.ship()
	file := filepath.Join(t.TempDir(), "undo.plan")
	c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--plan", file, "--reason", "CHG-2")
	as(t, "bob")
	c.mustRun("plan", "approve", file)
	out, errOut, err := c.run("apply", file, "--non-interactive")
	wantCode(t, err, ExitNeedsPerson, "")
	if !strings.Contains(errOut, "has replaced its state, so it can't be resumed any more") {
		t.Errorf("no note:\n%s\n%s", out, errOut)
	}
	c.in = "yes\n"
	c.mustRun("apply", file, "--resume")
}

// slotTool is the action s r ship, one run a slot, on one database. The undo of
// its first step waits, so a revert of it parks.
func slotTool() ([]System, map[string]*[4]*fakeStep) {
	slots := map[string]*[4]*fakeStep{}
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship", Params: []Param{{Name: "slot", Required: true}}, Touches: []Touch{{What: "db"}},
		Build: func(v Values) ([]engine.Step, error) {
			f := slots[v["slot"]]
			if f == nil {
				f = &[4]*fakeStep{{name: "a"}, {name: "b"}, {name: "un-b"}, {name: "after"}}
				slots[v["slot"]] = f
			}
			return []engine.Step{engine.Undo(f[0], engine.WaitFor("cool", time.Hour)), engine.Undo(f[1], f[2])}, nil
		},
	}}}}}}, slots
}

// resume-due goes on with a parked revert, and one that finds a newer change it
// would have to ask about stays parked for a person.
func TestResumeDueOfAParkedRevert(t *testing.T) {
	for _, newer := range []bool{false, true} {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		state := t.TempDir()
		tool, _ := slotTool()
		run := func(args ...string) (string, string, error) {
			t.Helper()
			return execute(t.Context(), state, tool, strings.NewReader(""), args...)
		}
		setClock(t, utcTime("2026-03-02 09:00"), "UTC")
		out, _, err := run("s", "r", "ship", "--slot", "one", "--output", "json")
		if err != nil {
			t.Fatal(err)
		}
		id := runIDOf(t, out)
		_, _, err = run("s", "r", "ship", "--slot", "one", "--revert", id)
		wantCode(t, err, ExitParked, "parked")
		if newer {
			setClock(t, utcTime("2026-03-02 09:30"), "UTC")
			if _, _, err := run("s", "r", "ship", "--slot", "two"); err != nil {
				t.Fatal(err)
			}
		}
		setClock(t, utcTime("2026-03-02 11:00"), "UTC")
		for range 2 {
			out, errOut, err := run("runs", "resume-due")
			if !newer {
				if err != nil || !strings.Contains(out, "resumed") {
					t.Fatalf("resume-due: %v\n%s\n%s", err, out, errOut)
				}
				break
			}
			// Twice: it is still parked after the first.
			if ExitCode(err) != ExitNeedsPerson || !strings.Contains(out, "needs person") {
				t.Fatalf("resume-due over a newer change: %v (exit %d)\n%s\n%s", err, ExitCode(err), out, errOut)
			}
		}
		if newer {
			out, _, err := run("runs", "due")
			if err != nil || !strings.Contains(out, "undo a") {
				t.Errorf("runs due: %v\n%s", err, out)
			}
		}
	}
}
