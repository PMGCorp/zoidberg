package cli

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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
	c.tool.b.applyErr = errors.New("boom")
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

// A revert that can undo nothing leaves the failed run to be resumed, also the
// one --undo-on-failure starts.
func TestARevertThatUndoesNothingLeavesTheRunResumable(t *testing.T) {
	for _, auto := range []bool{false, true} {
		c := newRevCtx(t)
		c.tool.noUndoA = true
		c.tool.b.applyErr = errors.New("boom")
		ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--output", "json"}
		var all string
		if auto {
			out, errOut, err := c.run(append(ship, "--undo-on-failure")...)
			wantCode(t, err, ExitFailed, "boom")
			all = out + errOut + err.Error()
		} else {
			out, _, err := c.run(ship...)
			wantCode(t, err, ExitFailed, "boom")
			out, errOut, err := c.undo(runIDOf(t, out))
			wantCode(t, err, ExitFailed, "")
			all = out + errOut + err.Error()
		}
		if !strings.Contains(all, "not-undone") && !strings.Contains(all, "not undone") {
			t.Errorf("auto %v: nothing says a isn't undone:\n%s", auto, all)
		}
		if strings.Contains(all, "has replaced its state") {
			t.Errorf("auto %v:\n%s", auto, all)
		}
		c.tool.b.applyErr = nil
		c.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--resume")
		if c.tool.a.applies != 1 || c.tool.c.applies != 1 {
			t.Errorf("auto %v: a %d, c %d applies", auto, c.tool.a.applies, c.tool.c.applies)
		}
	}
}

// The note that the run can't be resumed waits until its state is replaced: a
// step with no undo, passed on the way to a question, replaces nothing.
func TestTheNoteWaitsForTheStateToBeReplaced(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoB = true
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
	c.tool.c.applyErr = errors.New("boom")
	id := c.ship()
	c.in = "no\n"
	out, errOut, err := c.undo(id)
	wantCode(t, err, ExitFailed, "")
	if strings.Contains(out+errOut, "has replaced its state") {
		t.Errorf("stopped at its question:\n%s\n%s", out, errOut)
	}
}

// onFirstRead calls do when the first answer is asked for.
type onFirstRead struct {
	do func()
	r  io.Reader
}

func (o *onFirstRead) Read(p []byte) (int, error) {
	if o.do != nil {
		o.do()
		o.do = nil
	}
	return o.r.Read(p)
}

// A yes to a manual undo that can't be written down says to revert again, and
// not to resume: neither the general line about --resume nor the advice of
// --undo-on-failure is said beside it.
func TestAYesThatCantBeRecordedSaysNotToResume(t *testing.T) {
	for _, auto := range []bool{false, true} {
		c := newRevCtx(t)
		c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
		c.tool.b.applyErr = errors.New("boom")
		args := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}
		if auto {
			args = append(args, "--undo-on-failure")
		} else {
			out, _, err := c.run(append(args, "--output", "json")...)
			wantCode(t, err, ExitFailed, "boom")
			args = append(args, "--revert", runIDOf(t, out))
		}
		var dirs []string
		in := &onFirstRead{r: strings.NewReader("yes\n"), do: func() {
			filepath.WalkDir(c.state, func(path string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					dirs = append(dirs, path)
					os.Chmod(path, 0o500)
				}
				return nil
			})
		}}
		out, errOut, err := execute(t.Context(), c.state, c.tool.systems(), in, append([]string{"--config", c.cfg}, args...)...)
		for _, d := range dirs {
			os.Chmod(d, 0o700)
		}
		if err == nil || len(dirs) == 0 {
			t.Fatalf("auto %v: %v, %d dirs", auto, err, len(dirs))
		}
		all := out + errOut + err.Error()
		if strings.Contains(all, resumeHint) {
			t.Errorf("auto %v: says to resume beside an error that says not to:\n%s", auto, all)
		}
		for _, want := range []string{"undo a", "the yes was not recorded (", "permission denied", "revert again with --revert ", "don't resume that run with --resume"} {
			if !strings.Contains(all, want) {
				t.Errorf("auto %v: no %q in:\n%s", auto, want, all)
			}
		}
		// The command named has the --reason this target asks for.
		if !regexp.MustCompile(`revert again with --revert \S+ --reason WHY,`).MatchString(all) {
			t.Errorf("auto %v: no --reason in:\n%s", auto, all)
		}
		for _, not := range []string{"same command with --resume", "so resume the run", "undo with --revert"} {
			if strings.Contains(all, not) {
				t.Errorf("auto %v: %q in:\n%s", auto, not, all)
			}
		}
	}
}

// A plan that failed is spent once something of it was undone, not because a
// revert of its run was started and stopped.
func TestAPlanIsContinuedAfterARevertThatUndidNothing(t *testing.T) {
	for _, auto := range []bool{false, true} {
		c := newRevCtx(t)
		c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
		c.tool.b.applyErr = errors.New("boom")
		setClock(t, utcTime("2026-03-02 10:00"), "UTC")
		as(t, "alice")
		file := filepath.Join(t.TempDir(), "ship.plan")
		c.mustRun("--target", "prod", "s", "r", "ship", "--plan", file, "--reason", "CHG-1")
		as(t, "bob")
		c.mustRun("plan", "approve", file)
		if auto {
			_, _, err := c.run("apply", file, "--undo-on-failure", "--non-interactive")
			wantCode(t, err, ExitNeedsPerson, "")
		} else {
			out, _, err := c.run("apply", file, "--output", "json")
			wantCode(t, err, ExitFailed, "boom")
			c.in = "no\n"
			_, _, err = c.run("--target", "prod", "s", "r", "ship", "--revert", runIDOf(t, out), "--reason", "CHG-2")
			wantCode(t, err, ExitFailed, "")
		}
		c.in = ""
		c.tool.b.applyErr = nil
		c.mustRun("apply", file, "--resume")
		if c.tool.a.applies != 1 || c.tool.c.applies != 1 {
			t.Errorf("auto %v: a %d, c %d applies", auto, c.tool.a.applies, c.tool.c.applies)
		}
	}
}

// With the state gone or unreadable there is nothing to show that a revert of a
// plan's run undid nothing, and the plan is spent.
func TestAPlanWithARevertAndNoStateIsSpent(t *testing.T) {
	for name, spoil := range map[string]func(string) error{
		"gone":       os.Remove,
		"unreadable": func(p string) error { return os.WriteFile(p, []byte("{"), 0o600) },
	} {
		c := newRevCtx(t)
		c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
		c.tool.b.applyErr = errors.New("boom")
		setClock(t, utcTime("2026-03-02 10:00"), "UTC")
		as(t, "alice")
		file := filepath.Join(t.TempDir(), "ship.plan")
		c.mustRun("--target", "prod", "s", "r", "ship", "--plan", file, "--reason", "CHG-1")
		as(t, "bob")
		c.mustRun("plan", "approve", file)
		out, _, err := c.run("apply", file, "--output", "json")
		wantCode(t, err, ExitFailed, "boom")
		c.in = "no\n"
		_, _, err = c.run("--target", "prod", "s", "r", "ship", "--revert", runIDOf(t, out), "--reason", "CHG-2")
		wantCode(t, err, ExitFailed, "")
		found := 0
		filepath.WalkDir(c.state, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == "state.json" {
				found++
				if err := spoil(path); err != nil {
					t.Fatal(err)
				}
			}
			return nil
		})
		if found != 1 {
			t.Fatalf("%s: %d state files", name, found)
		}
		_, _, err = c.run("apply", file, "--resume")
		wantCode(t, err, ExitPlanRefused, "so it is spent")
	}
}

// A revert plan of a parked run ends the park at once, and apply --resume
// finishes it; apply without --resume names that command.
func TestAnAppliedRevertPlanOfAParkedRun(t *testing.T) {
	c := newRevCtx(t)
	c.tool.soak = true
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	out, _, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--output", "json")
	wantCode(t, err, ExitParked, "parked")
	file := filepath.Join(t.TempDir(), "undo.plan")
	c.mustRun("--target", "prod", "s", "r", "ship", "--revert", runIDOf(t, out), "--plan", file, "--reason", "CHG-2")
	as(t, "bob")
	c.mustRun("plan", "approve", file)
	out, errOut, err := c.run("apply", file, "--non-interactive")
	wantCode(t, err, ExitNeedsPerson, "")
	if !strings.Contains(errOut, "ended the park") {
		t.Errorf("no note:\n%s\n%s", out, errOut)
	}
	setClock(t, utcTime("2026-03-02 12:00"), "UTC")
	for _, args := range [][]string{{"runs"}, {"runs", "due"}, {"runs", "resume-due"}} {
		// The park is over everywhere.
		out := c.mustRun(args...)
		want := map[string]string{"runs": "abandoned", "due": "no run is parked", "resume-due": "nothing is due"}[args[len(args)-1]]
		if !strings.Contains(out, want) || strings.Contains(out, " parked  ") {
			t.Errorf("%v: no %q, or a parked run:\n%s", args, want, out)
		}
	}
	_, _, err = c.run("apply", file)
	if err == nil || !strings.Contains(err.Error(), "apply "+file+" --resume") {
		t.Errorf("apply again: %v", err)
	}
	c.in = "yes\n"
	c.mustRun("apply", file, "--resume")
	if c.tool.a.applies != 1 || c.tool.b.applies != 0 {
		t.Errorf("a %d, b %d applies", c.tool.a.applies, c.tool.b.applies)
	}
}
