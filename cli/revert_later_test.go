package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

// putBack is the change put back by hand, so that the next run makes it again
// and its undos have something to undo.
func (c *revCtx) putBack(names ...string) {
	t := c.tool
	for _, n := range names {
		switch n {
		case "a":
			t.a.done, t.ua.done = false, false
		case "b":
			t.b.done, t.ub.done = false, false
		case "c":
			t.c.done, t.uc.done = false, false
		}
	}
}

func (c *revCtx) refused(run, want string, extra ...string) {
	c.t.Helper()
	before := c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies
	_, _, err := c.undo(run, extra...)
	wantCode(c.t, err, ExitUsage, want)
	if got := c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies; got != before {
		c.t.Error("a refused revert undid something")
	}
}

// Newest first: once the later run is undone, the earlier one can be.
func TestRevertAfterTheLaterRunWasUndone(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.putBack("a", "b", "c")
	r2 := c.ship()
	c.refused(r1, "revert run "+r2[:8]+" instead")
	if _, _, err := c.undo(r2); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := c.undo(r1); err != nil {
		t.Errorf("after the later run was undone: %v\n%s", err, errOut)
	}
}

// A dry run of the later run's revert undoes nothing, so it frees nothing.
func TestRevertDryRunFreesNothing(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.putBack("a", "b", "c")
	r2 := c.ship()
	if _, _, err := c.undo(r2, "--dry-run"); err != nil {
		t.Fatal(err)
	}
	c.refused(r1, "revert run "+r2[:8]+" instead")
}

// A step with no undo is one no revert would touch, so a later run of it is not
// in the way, and is not named beside those that are.
func TestRevertPastALaterRunOfAStepWithoutUndo(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoC = true
	r1 := c.ship()
	c.putBack("c")
	c.ship() // changes c only
	_, _, err := c.undo(r1)
	wantCode(t, err, ExitFailed, "can't be undone: no undo is declared for c")
	if c.tool.ua.applies != 1 || c.tool.ub.applies != 1 {
		t.Errorf("undos: a %d, b %d", c.tool.ua.applies, c.tool.ub.applies)
	}

	c = newRevCtx(t)
	c.tool.noUndoC = true
	r1 = c.ship()
	c.putBack("a", "c")
	r2 := c.ship()
	c.refused(r1, "run "+r2[:8]+" changed a after run "+r1[:8])
}

// A revert that stopped part-way frees only what it did undo.
func TestRevertAfterALaterRunUndonePartWay(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.putBack("a", "b", "c")
	r2 := c.ship()
	c.tool.ub.applyErr = errors.New("locked")
	if _, _, err := c.undo(r2); err == nil { // c is undone, b fails, a not tried
		t.Fatal("the revert succeeded")
	}
	c.tool.ub.applyErr = nil
	c.refused(r1, "run "+r2[:8]+" changed a, b after run "+r1[:8])
	if _, _, err := c.undo(r2, "--resume"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.undo(r1); err != nil {
		t.Errorf("after the later run was undone: %v", err)
	}
}

// A manual undo answered no undid nothing.
func TestRevertAfterALaterRunsUndoWasRefused(t *testing.T) {
	c := newRevCtx(t)
	c.tool.manualUndo = &engine.Manual{StepName: "undo-a", Instruction: "delete a"}
	r1 := c.ship()
	c.putBack("a")
	r2 := c.ship() // changes a only
	c.in = "n\n"
	if _, _, err := c.undo(r2); err == nil {
		t.Fatal("the revert succeeded")
	}
	c.refused(r1, "run "+r2[:8]+" changed a after run "+r1[:8])
}

// A run that changed the step again after the undone one is in the way, and is
// the one named.
func TestRevertNamesTheRunStillInTheWay(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.putBack("a", "b", "c")
	r2 := c.ship()
	c.undo(r2)
	c.putBack("a")
	r3 := c.ship()
	c.refused(r1, "run "+r3[:8]+" changed a after run "+r1[:8])

	// With neither undone, the newest is named: the one that can be reverted.
	c = newRevCtx(t)
	r1 = c.ship()
	c.putBack("a")
	c.ship()
	c.putBack("a")
	r3 = c.ship()
	c.refused(r1, "revert run "+r3[:8]+" instead")
}

// When the run in the way can't be reverted yet either, for a step the first
// run never changed, the message says which to revert first.
func TestRevertNamesTheRunToRevertFirst(t *testing.T) {
	c := newRevCtx(t)
	c.tool.b.done = true
	r1 := c.ship() // a and c
	c.putBack("a", "b")
	r2 := c.ship() // a and b
	c.putBack("b")
	r3 := c.ship() // b
	c.refused(r1, "run "+r2[:8]+" changed a after run "+r1[:8]+", so undoing run "+r1[:8]+" now would undo that change; first revert run "+r3[:8]+", which changed b after run "+r2[:8])
	for _, id := range []string{r3, r2, r1} {
		if _, errOut, err := c.undo(id); err != nil {
			t.Fatalf("revert %s: %v\n%s", id[:8], err, errOut)
		}
	}
}

// A run undone by --undo-on-failure is not in the way either.
func TestRevertAfterALaterRunUndoneOnFailure(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.putBack("a", "b", "c")
	c.tool.c.applyErr = errors.New("boom")
	out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	if err == nil || !strings.Contains(errOut, "undoing the steps it changed") {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if _, errOut, err := c.undo(r1); err != nil {
		t.Errorf("after the failed run was undone: %v\n%s", err, errOut)
	}
}

// A revert that left a step as it was isn't listed as plain ok, and the run it
// reverted still counts as reverted, as it did.
func TestRevertWithAStepNotUndoneIsNotPlainOK(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoC = true
	r1 := c.ship()
	out, _, err := c.undo(r1, "--output", "json")
	wantCode(t, err, ExitFailed, "no undo is declared for c")
	id := runIDOf(t, out)

	for _, args := range [][]string{
		{"runs"}, {"runs", "show", id}, {"runs", "show", id, "--output", "markdown"},
		{"runs", "--result", "not-undone"}, {"runs", "export", "--since", "all"},
	} {
		if got := c.mustRun(args...); !strings.Contains(got, "not-undone") {
			t.Errorf("%v:\n%s", args, got)
		}
	}
	for _, args := range [][]string{{"runs", "--output", "json"}, {"runs", "show", id, "--output", "json"}} {
		if got := c.mustRun(args...); !strings.Contains(got, `"result":"not-undone"`) {
			t.Errorf("%v:\n%s", args, got)
		}
	}
	if got := c.mustRun("runs", "--result", "ok"); strings.Contains(got, id[:8]) {
		t.Errorf("listed as ok:\n%s", got)
	}
	if got := c.mustRun("runs", "show", id); strings.Contains(got, "not started") || strings.Contains(got, "--resume") {
		t.Errorf("it ran through:\n%s", got)
	}
}

// rot still takes a failed run as reverted when its revert left a step not undone.
func TestRotAfterARevertWithAStepNotUndone(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoA = true
	c.tool.c.applyErr = errors.New("boom")
	r1 := c.ship()
	if got := c.mustRun("rot", "--output", "json", "--all"); !strings.Contains(got, r1) {
		t.Fatalf("the failed run isn't named:\n%s", got)
	}
	c.undo(r1)
	if got := c.mustRun("rot", "--output", "json", "--all"); strings.Contains(got, r1) {
		t.Errorf("the reverted run is still named:\n%s", got)
	}
}

// A run is said to be undone only by a revert that ended ok: one that failed,
// or left a step as it was, is listed as tried. The JSON names them all.
func TestShowSaysUndoneOnlyWhenItIs(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		set          func(*revCtx)
	}{
		{"ok", "ok", func(*revCtx) {}},
		{"not undone", "not-undone", func(c *revCtx) { c.tool.noUndoC = true }},
		{"failed", "failed", func(c *revCtx) { c.tool.ub.applyErr = errors.New("locked") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRevCtx(t)
			tc.set(c)
			r1 := c.ship()
			out, _, _ := c.undo(r1, "--output", "json")
			id := runIDOf(t, out)

			text := strings.Join(strings.Fields(c.mustRun("runs", "show", r1)), " ")
			md := c.mustRun("runs", "show", r1, "--output", "markdown")
			undone := []string{"undone by run " + id, "| Undone by | run `" + id + "` |"}
			tried := []string{"revert tried run " + id + " (" + tc.result + ")", "| Revert tried | run `" + id + "` (" + tc.result + ") |"}
			want, not := undone, []string{"revert tried", "Revert tried"}
			if tc.result != "ok" {
				want, not = tried, []string{"undone by", "Undone by"}
			}
			for i, got := range []string{text, md} {
				if !strings.Contains(got, want[i]) || strings.Contains(got, not[i]) {
					t.Errorf("want %q, no %q:\n%s", want[i], not[i], got)
				}
			}
			if js := c.mustRun("runs", "show", r1, "--output", "json"); !strings.Contains(js, `"reverted_by":["`+id+`"]`) {
				t.Errorf("json:\n%s", js)
			}
		})
	}
}

// An undo found already done undoes the later run too: the earlier one can be
// reverted then.
func TestRevertAfterTheLaterRunsUndoWasFoundDone(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.putBack("a", "b", "c")
	r2 := c.ship()
	c.refused(r1, "revert run "+r2[:8]+" instead")
	c.tool.ua.done, c.tool.ub.done, c.tool.uc.done = true, true, true // put back by hand
	if out, _, err := c.undo(r2); err != nil || c.tool.ua.applies+c.tool.ub.applies+c.tool.uc.applies != 0 {
		t.Fatalf("the later run's revert: %v\n%s", err, out)
	}
	if _, errOut, err := c.undo(r1); err != nil {
		t.Errorf("after the later run was found undone: %v\n%s", err, errOut)
	}
}

// A revert that failed is failed, also when it had left a step with no undo.
func TestAFailedRevertWithAStepNotUndoneIsFailed(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoC = true
	r1 := c.ship()
	c.tool.ub.applyErr = errors.New("boom")
	out, _, err := c.undo(r1, "--output", "json")
	wantCode(t, err, ExitFailed, "boom")
	id := runIDOf(t, out)
	if got := c.mustRun("runs", "show", id, "--output", "json"); !strings.Contains(got, `"result":"failed"`) {
		t.Errorf("show:\n%s", got)
	}
	if got := c.mustRun("runs", "--result", "not-undone"); strings.Contains(got, id[:8]) {
		t.Errorf("listed as not-undone:\n%s", got)
	}
}

// The export's --result not-undone gives the revert that left a step, and
// nothing else.
func TestExportResultNotUndone(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoC = true
	r1 := c.ship()
	out, _, _ := c.undo(r1, "--output", "json")
	id := runIDOf(t, out)
	got := c.mustRun("runs", "export", "--since", "all", "--result", "not-undone")
	var rows []string
	for line := range strings.Lines(got) {
		if strings.Contains(line, id) || strings.Contains(line, r1+",") {
			rows = append(rows, line)
		}
	}
	if len(rows) != 1 || !strings.HasPrefix(rows[0], id+",") || !strings.Contains(rows[0], "not-undone") {
		t.Errorf("export:\n%s", got)
	}
}
