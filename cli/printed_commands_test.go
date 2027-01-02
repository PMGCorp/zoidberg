package cli

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

var printedContinue = regexp.MustCompile(`continue the undo with (--revert \S+ --resume(?: --reason WHY)?)`)

// filled is a printed command's words with a reason where it leaves one to fill in.
func filled(printed string) []string {
	return strings.Fields(strings.Replace(printed, "WHY", "CHG-9", 1))
}

// printedUndo is the command a failed undo printed to go on with it.
func printedUndo(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	m := printedContinue.FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("no command to continue the undo in %v", err)
	}
	return filled(m[1])
}

// The command printed after a failed --undo-on-failure goes on with that undo
// on a target that asks for a yes, once it has that yes.
func TestContinuingAnUndoOnFailureOnAConfirmTarget(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		extra    []string
	}{
		{"answered", "yes\n", nil},
		{"--yes", "", []string{"--yes"}},
		{"by a second person", "yes\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as(t, "alice")
			c := newRevCtx(t)
			c.cfg = writeConfig(t, sureConfig)
			c.tool.c.applyErr = errors.New("boom")
			c.tool.ua.applyErr = errors.New("undo boom")
			_, _, err := c.run("--target", "sure", "s", "r", "ship", "--undo-on-failure", "--yes")
			resume := append([]string{"--target", "sure", "s", "r", "ship"}, printedUndo(t, err)...)
			if tc.name == "by a second person" {
				as(t, "bob")
			}
			c.tool.ua.applyErr = nil

			// Asked first: without a terminal nothing changes, and it can still
			// be continued.
			_, _, err = c.run(append(resume, "--non-interactive")...)
			wantCode(t, err, ExitNeedsPerson, "")
			c.in = "no\n"
			_, _, err = c.run(resume...)
			wantCode(t, err, ExitFailed, "not confirmed")
			if c.tool.ua.applies != 1 || c.tool.ub.applies != 1 {
				t.Fatalf("before the yes: undo a %d, undo b %d applies", c.tool.ua.applies, c.tool.ub.applies)
			}

			c.in = tc.in
			out, errOut, err := c.run(append(resume, tc.extra...)...)
			if err != nil {
				t.Fatalf("%v: %v\n%s\n%s", resume, err, out, errOut)
			}
			if c.tool.ua.applies != 2 || c.tool.ub.applies != 1 {
				t.Errorf("undo a %d, undo b %d applies, want 2 and 1", c.tool.ua.applies, c.tool.ub.applies)
			}
		})
	}
}

// An undo that parked is gone on with by resume-due, which needs a person on a
// target that asks for a yes, and by --resume with that yes.
func TestAParkedUndoOnFailureOnAConfirmTarget(t *testing.T) {
	c := newRevCtx(t)
	c.cfg = writeConfig(t, sureConfig)
	c.tool.c.applyErr = errors.New("boom")
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
	out, _, err := c.run("--target", "sure", "s", "r", "ship", "--undo-on-failure", "--yes", "--non-interactive", "--output", "json")
	wantCode(t, err, ExitNeedsPerson, "")
	resume := append([]string{"--target", "sure", "s", "r", "ship"}, printedUndo(t, err)...)
	c.in = "yes\ny\n"
	if o, errOut, err := c.run(resume...); err != nil {
		t.Fatalf("%v: %v\n%s\n%s\n%s", resume, err, out, o, errOut)
	}
}

// The same command after a failed apply of a plan.
func TestContinuingAnUndoOnFailureOfAPlan(t *testing.T) {
	as(t, "alice")
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true, "confirm": true}}}`)
	undoB := &fakeStep{name: "un-b", applyErr: errors.New("undo boom")}
	tool := p.tool.systems()
	build := tool[0].Resources[0].Actions[0].Build
	tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
		steps, err := build(v)
		steps[1] = engine.Undo(steps[1], undoB)
		return steps, err
	}
	run := func(in string, args ...string) (string, string, error) {
		t.Helper()
		return execute(t.Context(), p.state, tool, strings.NewReader(in), append([]string{"--config", p.cfg}, args...)...)
	}
	if _, errOut, err := run("", "--target", "prod", "s", "r", "ship", "--plan", p.plan, "--reason", "CHG-1"); err != nil {
		t.Fatalf("plan: %v\n%s", err, errOut)
	}
	as(t, "bob")
	if _, errOut, err := run("", "plan", "approve", p.plan); err != nil {
		t.Fatalf("approve: %v\n%s", err, errOut)
	}
	p.tool.c.applyErr = errors.New("boom")
	_, _, err := run("", "apply", p.plan, "--undo-on-failure", "--yes")
	resume := append([]string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-2"}, printedUndo(t, err)...)
	undoB.applyErr = nil
	if out, errOut, err := run("yes\n", resume...); err != nil || undoB.applies != 2 {
		t.Fatalf("%v: %v, undo b %d applies\n%s\n%s", resume, err, undoB.applies, out, errOut)
	}
}

// Steps that did change since are still refused, on such a target too.
func TestContinuingAnUndoOfChangedStepsIsRefused(t *testing.T) {
	c := newRevCtx(t)
	c.cfg = writeConfig(t, sureConfig)
	c.tool.c.applyErr = errors.New("boom")
	c.tool.ua.applyErr = errors.New("undo boom")
	_, _, err := c.run("--target", "sure", "s", "r", "ship", "--undo-on-failure", "--yes")
	resume := append([]string{"--target", "sure", "s", "r", "ship"}, printedUndo(t, err)...)
	c.tool.version, c.tool.ua.applyErr = "2", nil
	_, _, err = c.run(append(resume, "--yes")...)
	wantCode(t, err, ExitUsage, "changed since its last run started")
	if c.tool.ua.applies != 1 {
		t.Errorf("undo a %d applies", c.tool.ua.applies)
	}
}

// resume-due can't answer a target's question for an undo that parked, so it
// leaves it parked for a person.
func TestResumeDueOfAParkedUndoOnAConfirmTarget(t *testing.T) {
	c := newRevCtx(t)
	c.cfg = writeConfig(t, sureConfig)
	c.tool.c.applyErr = errors.New("boom")
	c.tool.manualUndo = engine.WaitFor("drain", 50*time.Millisecond)
	_, _, err := c.run("--target", "sure", "s", "r", "ship", "--undo-on-failure", "--yes")
	wantCode(t, err, ExitParked, "")
	resume := append([]string{"--target", "sure", "s", "r", "ship"}, printedUndo(t, err)...)
	time.Sleep(100 * time.Millisecond)
	out, errOut, err := c.run("runs", "resume-due")
	wantCode(t, err, ExitNeedsPerson, "")
	if !strings.Contains(out+errOut, "1 due") || strings.Contains(out+errOut, "changed since") {
		t.Errorf("resume-due:\n%s\n%s", out, errOut)
	}
	c.in = "yes\n"
	if out, errOut, err := c.run(resume...); err != nil {
		t.Fatalf("by hand: %v\n%s\n%s", err, out, errOut)
	}
}

var printedPlan = regexp.MustCompile(`(--revert \S+ --plan FILE(?: --reason WHY)?), have someone else approve it with tool plan approve FILE, then run tool apply FILE`)

// On a target that needs an approved plan a revert by hand is refused, so what
// is printed after a failed undo is a plan of one, and following it finishes
// the undo.
func TestThePlanPrintedAfterAFailedUndoFinishesIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		manual bool // a's undo is a manual step, which stops before it changes anything
	}{
		{name: "an undo failed"},
		{name: "stopped before it changed anything", manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as(t, "alice")
			p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true, "require_plan": true}}}`)
			p.tool.a.done = false
			undoA := &fakeStep{name: "un-a", applyErr: errors.New("undo boom")}
			undoB := &fakeStep{name: "un-b"}
			tool := p.tool.systems()
			build := tool[0].Resources[0].Actions[0].Build
			tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
				steps, err := build(v)
				steps[0] = engine.Undo(steps[0], undoA)
				steps[1] = engine.Undo(steps[1], undoB)
				if tc.manual {
					steps[1] = engine.Undo(p.tool.b, &engine.Manual{StepName: "tell", Instruction: "tell them"})
				}
				return steps, err
			}
			run := func(in string, args ...string) (string, string, error) {
				t.Helper()
				return execute(t.Context(), p.state, tool, strings.NewReader(in), append([]string{"--config", p.cfg}, args...)...)
			}
			approve := func(plan string) {
				t.Helper()
				as(t, "bob")
				if _, errOut, err := run("", "plan", "approve", plan); err != nil {
					t.Fatalf("approve: %v\n%s", err, errOut)
				}
				as(t, "alice")
			}
			ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}
			if _, errOut, err := run("", append(ship, "--plan", p.plan)...); err != nil {
				t.Fatalf("plan: %v\n%s", err, errOut)
			}
			approve(p.plan)
			p.tool.c.applyErr = errors.New("boom")
			_, _, err := run("", "apply", p.plan, "--undo-on-failure", "--non-interactive")
			if err == nil {
				t.Fatal("the apply didn't fail")
			}
			m := printedPlan.FindStringSubmatch(err.Error())
			if m == nil {
				t.Fatalf("no plan of the undo in %v", err)
			}
			undoA.applyErr = nil
			undo := filepath.Join(t.TempDir(), "undo.plan")
			args := append(ship, filled(strings.Replace(m[1], "FILE", undo, 1))...)
			if out, errOut, err := run("", args...); err != nil {
				t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
			}
			approve(undo)
			if out, errOut, err := run("y\n", "apply", undo); err != nil {
				t.Fatalf("apply %s: %v\n%s\n%s", undo, err, out, errOut)
			}
			if tc.manual {
				if undoA.applies != 1 {
					t.Errorf("undo a %d applies, want 1", undoA.applies)
				}
			} else if undoA.applies != 2 || undoB.applies != 1 {
				t.Errorf("undo a %d, undo b %d applies, want 2 and 1", undoA.applies, undoB.applies)
			}
		})
	}
}

var printedAbandon = regexp.MustCompile(`end the parked undo with (--abandon --reason) WHY, then undo the rest with (--revert \S+ --plan FILE --reason WHY), have someone else approve it with tool plan approve FILE, then run tool apply FILE; the wait starts again`)

// A parked undo on a target that needs an approved plan can't be gone on with
// by --resume, so what is printed ends it and plans the rest of it. Undos
// already done stay done, and the wait starts again.
func TestTheWayPrintedForAParkedUndoFinishesIt(t *testing.T) {
	const wait = 300 * time.Millisecond
	for _, tc := range []struct {
		name   string
		waitAt int  // the step whose undo is the wait; b's undo runs first
		plan   bool // read what a plan of the undo meets, not the failed run
	}{
		{name: "one undo done, after the failed run", waitAt: 0},
		{name: "one undo left, after the failed run", waitAt: 1},
		{name: "one undo done, when a plan of it is applied", waitAt: 0, plan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as(t, "alice")
			p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true, "require_plan": true}}}`)
			p.tool.a.done = false
			fakes := []*fakeStep{{name: "un-a"}, {name: "un-b"}}
			other := fakes[1-tc.waitAt]
			tool := p.tool.systems()
			build := tool[0].Resources[0].Actions[0].Build
			tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
				steps, err := build(v)
				for i, f := range fakes {
					var undo engine.Step = f
					if i == tc.waitAt {
						undo = engine.WaitFor("drain", wait)
					}
					steps[i] = engine.Undo(steps[i], undo)
				}
				return steps, err
			}
			run := func(in string, args ...string) (string, string, error) {
				t.Helper()
				return execute(t.Context(), p.state, tool, strings.NewReader(in), append([]string{"--config", p.cfg}, args...)...)
			}
			approve := func(plan string) {
				t.Helper()
				as(t, "bob")
				if _, errOut, err := run("", "plan", "approve", plan); err != nil {
					t.Fatalf("approve: %v\n%s", err, errOut)
				}
				as(t, "alice")
			}
			action := []string{"--target", "prod", "s", "r", "ship"}
			ship := append(slices.Clone(action), "--reason", "CHG-1")
			planUndo := func(flags string) string {
				t.Helper()
				file := filepath.Join(t.TempDir(), "undo.plan")
				args := append(slices.Clone(ship), filled(strings.Replace(flags, "FILE", file, 1))...)
				if out, errOut, err := run("", args...); err != nil {
					t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
				}
				approve(file)
				return file
			}
			if _, errOut, err := run("", append(slices.Clone(ship), "--plan", p.plan)...); err != nil {
				t.Fatalf("plan: %v\n%s", err, errOut)
			}
			approve(p.plan)
			p.tool.c.applyErr = errors.New("boom")
			_, _, err := run("", "apply", p.plan, "--undo-on-failure", "--non-interactive")
			wantCode(t, err, ExitParked, "")
			if tc.plan {
				id := regexp.MustCompile(`--revert (\S+)`).FindStringSubmatch(err.Error())[1]
				_, _, err = run("y\n", "apply", planUndo("--revert "+id+" --plan FILE"))
				wantCode(t, err, ExitLocked, "a revert of run")
			}
			m := printedAbandon.FindStringSubmatch(err.Error())
			if m == nil {
				t.Fatalf("no way to finish the undo in %v", err)
			}

			time.Sleep(wait) // past the first wait, which starts again all the same
			abandon := append(append(slices.Clone(action), strings.Fields(m[1])...), "CHG-2")
			if out, errOut, err := run("", abandon...); err != nil {
				t.Fatalf("%v: %v\n%s\n%s", abandon, err, out, errOut)
			}
			undo := planUndo(m[2])
			_, _, err = run("y\n", "apply", undo)
			wantCode(t, err, ExitParked, "run the same command with --resume")
			time.Sleep(wait)
			if out, errOut, err := run("y\n", "apply", undo, "--resume"); err != nil {
				t.Fatalf("resume: %v\n%s\n%s", err, out, errOut)
			}
			if other.applies != 1 {
				t.Errorf("%s: %d applies, want 1", other.name, other.applies)
			}
		})
	}
}

var (
	printedApplyResume = regexp.MustCompile(`go on with it with tool (apply FILE --resume), where FILE is the plan it applied`)
	printedDrop        = regexp.MustCompile(`drop it with (--abandon --reason) WHY`)
	printedUndoPlan    = regexp.MustCompile(`undo what it changed with (--revert \S+ --plan FILE --reason WHY), have someone else approve it with tool plan approve FILE, then run tool apply FILE`)
)

// A run or a revert that a plan started and that is parked, on a target that
// needs an approved plan: every way the refusal over it names goes through.
func TestTheWaysPrintedOverAParkedPlanWork(t *testing.T) {
	const wait = 300 * time.Millisecond
	for _, tc := range []struct {
		name   string
		revert bool // the parked one is a revert applied from a plan
		way    string
	}{
		{name: "a run, gone on with", way: "resume"},
		{name: "a run, dropped", way: "drop"},
		{name: "a run, undone", way: "undo"},
		{name: "a revert, gone on with", revert: true, way: "resume"},
		{name: "a revert, dropped", revert: true, way: "drop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as(t, "alice")
			p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true, "require_plan": true}}}`)
			p.tool.a.done = false
			undoA := &fakeStep{name: "un-a"}
			tool := p.tool.systems()
			build := tool[0].Resources[0].Actions[0].Build
			tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
				steps, err := build(v)
				steps[0] = engine.Undo(steps[0], undoA)
				if tc.revert {
					steps[1] = engine.Undo(steps[1], engine.WaitFor("drain", wait))
					steps[2] = engine.Undo(steps[2], &fakeStep{name: "un-c"})
				} else {
					steps[1] = engine.WaitFor("drain", wait)
				}
				return steps, err
			}
			run := func(in string, args ...string) (string, string, error) {
				t.Helper()
				return execute(t.Context(), p.state, tool, strings.NewReader(in), append([]string{"--config", p.cfg}, args...)...)
			}
			action := []string{"--target", "prod", "s", "r", "ship"}
			ship := append(slices.Clone(action), "--reason", "CHG-1")
			n := 0
			planned := func(flags ...string) string {
				t.Helper()
				n++
				file := filepath.Join(t.TempDir(), "x.plan")
				args := append(slices.Clone(ship), flags...)
				if i := slices.Index(args, "FILE"); i >= 0 {
					args[i] = file
				} else {
					args = append(args, "--plan", file)
				}
				if out, errOut, err := run("", args...); err != nil {
					t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
				}
				as(t, "bob")
				if _, errOut, err := run("", "plan", "approve", file); err != nil {
					t.Fatalf("approve: %v\n%s", err, errOut)
				}
				as(t, "alice")
				return file
			}
			first := planned()
			var other, parked string // other is a plan to meet the refusal with
			if tc.revert {
				p.tool.c.applyErr = nil
				if out, errOut, err := run("", "apply", first); err != nil {
					t.Fatalf("apply: %v\n%s\n%s", err, out, errOut)
				}
				runs, _, err := run("", "runs", "--output", "json")
				if err != nil {
					t.Fatal(err)
				}
				rid := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(runs)[1]
				parked = planned("--revert", rid)
				other = planned("--revert", rid)
				_, _, err = run("y\n", "apply", parked)
				wantCode(t, err, ExitParked, "")
			} else {
				parked, other = first, planned()
				_, _, err := run("", "apply", parked)
				wantCode(t, err, ExitParked, "")
			}
			_, _, err := run("y\n", "apply", other)
			wantCode(t, err, ExitLocked, "is parked")
			match := func(re *regexp.Regexp) []string {
				t.Helper()
				m := re.FindStringSubmatch(err.Error())
				if m == nil {
					t.Fatalf("%v not in %v", re, err)
				}
				return filled(m[1])
			}
			resume, drop := match(printedApplyResume), match(printedDrop)
			var undo []string
			if !tc.revert {
				undo = match(printedUndoPlan)
			}
			time.Sleep(wait)
			var args []string
			switch tc.way {
			case "resume":
				resume[1] = parked
				args = resume
			case "drop":
				args = append(append(slices.Clone(action), drop...), "CHG-2")
			case "undo":
				args = []string{"apply", planned(undo...)}
			}
			if out, errOut, err := run("y\n", args...); err != nil {
				t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
			}
			if tc.way == "undo" && undoA.applies != 1 {
				t.Errorf("undo a: %d applies", undoA.applies)
			}
		})
	}
}

// A plan whose run lost its state is spent, and is said to be undone only when
// something was.
func TestASpentPlanSaysWhatBecameOfItsRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		after   string // what took the state of the failed run
		undoErr error
		undone  bool
	}{
		{name: "a revert that undid it", after: "revert", undone: true},
		{name: "a revert that undid nothing", after: "revert", undoErr: errors.New("undo boom")},
		{name: "a later run", after: "run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as(t, "alice")
			p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true}}}`)
			p.tool.a.done = false
			tool := p.tool.systems()
			build := tool[0].Resources[0].Actions[0].Build
			tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
				steps, err := build(v)
				steps[0] = engine.Undo(steps[0], &fakeStep{name: "un-a"})
				steps[1] = engine.Undo(steps[1], &fakeStep{name: "un-b", applyErr: tc.undoErr})
				return steps, err
			}
			run := func(in string, args ...string) (string, string, error) {
				t.Helper()
				return execute(t.Context(), p.state, tool, strings.NewReader(in), append([]string{"--config", p.cfg}, args...)...)
			}
			ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}
			if _, errOut, err := run("", append(slices.Clone(ship), "--plan", p.plan)...); err != nil {
				t.Fatalf("plan: %v\n%s", err, errOut)
			}
			as(t, "bob")
			if _, errOut, err := run("", "plan", "approve", p.plan); err != nil {
				t.Fatalf("approve: %v\n%s", err, errOut)
			}
			as(t, "alice")
			p.tool.c.applyErr = errors.New("boom")
			if _, _, err := run("", "apply", p.plan, "--yes"); err == nil {
				t.Fatal("the apply didn't fail")
			}
			p.tool.c.applyErr = nil
			if tc.after == "revert" {
				runs, _, err := run("", "runs", "--output", "json")
				if err != nil {
					t.Fatal(err)
				}
				id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(runs)[1]
				_, errOut, err := run("", append(slices.Clone(ship), "--revert", id, "--yes")...)
				if (err != nil) != (tc.undoErr != nil) {
					t.Fatalf("revert: %v\n%s", err, errOut)
				}
			} else if _, errOut, err := run("", append(slices.Clone(ship), "--yes")...); err != nil {
				t.Fatalf("later run: %v\n%s", err, errOut)
			}
			for _, resume := range [][]string{nil, {"--resume"}} {
				_, _, err := run("", append([]string{"apply", p.plan, "--yes"}, resume...)...)
				wantCode(t, err, ExitPlanRefused, "make a new plan")
				if got := strings.Contains(err.Error(), "was undone"); got != tc.undone {
					t.Errorf("%v: says undone %v: %v", resume, got, err)
				}
				cant := "its run can't be resumed any more"
				if tc.after == "run" && resume != nil {
					cant = "--resume can't continue it"
				}
				if !tc.undone && !strings.Contains(err.Error(), cant) {
					t.Errorf("%v: %v", resume, err)
				}
			}
		})
	}
}

// The line that says --resume goes on is decided by what zoidberg itself said,
// so a step's own error can't leave it out, and an undo that undid nothing
// doesn't either.
func TestAFailedRunThatCanBeResumedSaysSoOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause string
		flags []string
	}{
		{name: "the step's own error has --resume in it", cause: "git rebase --resume failed"},
		{name: "--undo-on-failure could undo nothing", cause: "boom", flags: []string{"--undo-on-failure"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as(t, "alice")
			p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}}}}`)
			p.tool.a.done = false
			p.tool.c.applyErr = errors.New(tc.cause)
			args := append([]string{"--config", p.cfg, "--target", "prod", "s", "r", "ship"}, tc.flags...)
			_, _, err := execute(t.Context(), p.state, p.tool.systems(), strings.NewReader(""), args...)
			if err == nil || strings.Count(err.Error(), resumeHint) != 1 {
				t.Errorf("want the line once: %v", err)
			}
		})
	}
}

// A revert of an older run takes the state a newer run left. If that run didn't
// finish, the revert says once that it can't be resumed any more.
func TestARevertOfAnOlderRunSaysWhichNewerRunItEnds(t *testing.T) {
	for _, failed := range []bool{true, false} {
		c := newRevCtx(t)
		old := c.ship()
		if failed {
			c.tool.a.done = false
			c.tool.a.applyErr = errors.New("boom")
		}
		newer := c.ship()
		out, errOut, err := c.undo(old, "--yes")
		if err != nil {
			t.Fatalf("failed %v: %v\n%s\n%s", failed, err, out, errOut)
		}
		want := 0
		if failed {
			want = 1
		}
		note := "run " + newer[:8] + " didn't finish, and this revert has replaced its state, so it can't be resumed any more"
		if all := out + errOut; strings.Count(all, note) != want || strings.Count(all, "has replaced its state") != want {
			t.Errorf("failed %v: want the note %d times:\n%s", failed, want, all)
		}
	}
}

// resume-due has no --yes, so a gate it meets is answered by the command it
// prints to resume by hand, which goes through as printed.
func TestResumeDueAtAGatePrintsTheResumeByHand(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg := t.TempDir(), writeConfig(t, `{"targets": {"sure": {"confirm": true}}}`)
	tool := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship",
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.WaitFor("cool", time.Hour), &engine.Gate{StepName: "go", Summary: "Go on?"}}, nil
		},
	}}}}}}
	run := func(args ...string) (string, string, error) {
		t.Helper()
		return execute(t.Context(), state, tool, strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
	}
	ship := []string{"--target", "sure", "s", "r", "ship"}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	_, _, err := run(append(ship, "--yes")...)
	wantCode(t, err, ExitParked, "parked")
	setClock(t, utcTime("2026-03-02 11:00"), "UTC")
	out, errOut, err := run("runs", "resume-due", "--reason", "CHG-1 cut over")
	if ExitCode(err) != ExitNeedsPerson || strings.Contains(out+errOut, "rerun with --yes") {
		t.Fatalf("resume-due: %v (exit %d)\n%s\n%s", err, ExitCode(err), out, errOut)
	}
	m := regexp.MustCompile(`resume it by hand with: (tool .* --resume --yes --reason 'CHG-1 cut over')`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no command to resume by hand:\n%s\n%s", out, errOut)
	}
	// The quoted reason is the last word.
	words, _, _ := strings.Cut(m[1], " --reason ")
	if out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), append(strings.Fields(words)[1:], "--reason", "CHG-1 cut over")...); err != nil {
		t.Fatalf("%s: %v\n%s\n%s", m[1], err, out, errOut)
	}
}

// A result no run can have is refused wherever runs are filtered by one, and
// not answered with an empty list.
func TestAResultNoRunCanHaveIsRefused(t *testing.T) {
	c := newRevCtx(t)
	c.ship()
	for _, cmd := range [][]string{{"runs"}, {"runs", "watch"}, {"runs", "export", "--since", "all"}} {
		out, errOut, err := c.run(append(cmd, "--result", "nope")...)
		wantCode(t, err, ExitUsage, `--result must be one of ok, failed, parked, abandoned, unfinished, refused, unlocked, not-undone, dry-run, not "nope"`)
		if strings.Contains(out+errOut, "no runs") {
			t.Errorf("%v:\n%s\n%s", cmd, out, errOut)
		}
	}
	for _, result := range exportResults {
		if _, errOut, err := c.run("runs", "--result", result); err != nil {
			t.Errorf("--result %s: %v\n%s", result, err, errOut)
		}
	}
}
