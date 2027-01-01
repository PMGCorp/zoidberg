package cli

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

var printedContinue = regexp.MustCompile(`continue the undo with (--revert \S+ --resume)`)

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
	return strings.Fields(m[1])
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
