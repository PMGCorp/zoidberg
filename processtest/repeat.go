package processtest

import (
	"fmt"
	"slices"
	"strings"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
)

// AlreadyDone names the steps the first run of AssertSafeToRepeat finds done
// when it reaches them: a step that only looks, or work the test set up.
func (x *Tool) AlreadyDone(steps ...string) *Tool {
	x.alreadyDone = append(x.alreadyDone, steps...)
	return x
}

// RunsAgain names the steps that are meant to apply on every run, such as one
// with no check. Such a step may change the fake system each time, so
// AssertSafeToRepeat then doesn't compare the Snapshot over its second run.
func (x *Tool) RunsAgain(steps ...string) *Tool {
	x.runsAgain = append(x.runsAgain, steps...)
	return x
}

// StaysDone names the steps whose check still says done after their undo,
// because the undo makes up for the work instead of removing it, as a refund
// does for a charge.
func (x *Tool) StaysDone(steps ...string) *Tool {
	x.staysDone = append(x.staysDone, steps...)
	return x
}

// Snapshot gives AssertSafeToRepeat what can change in the fake system, as
// text. A dry run, a second run and a second undo must leave it as it was.
func (x *Tool) Snapshot(read func() string) *Tool {
	x.snapshot = read
	return x
}

// AssertSafeToRepeat runs the action against the test's fakes, in which nothing
// is done yet, and fails the test at the first of these that doesn't hold:
//
//   - two dry runs answer the same (one that fails is not a failure);
//   - a run succeeds and applies every step that doesn't ask;
//   - --revert of that run succeeds, a second --revert applies nothing, and
//     the next run does the undone steps again;
//   - a last run skips every step that doesn't ask.
//
// It never calls Apply on a step whose check says done. It needs every question
// answered with Answer. A step with no undo is left out of the undo and named in
// the test's log. It doesn't support a step that parks the run (engine.WaitFor,
// engine.WaitUntil or Limits.Park).
//
// It can't break your system, so it can't see whether a check that can't tell
// returns an error rather than "not done". It sees a check that writes only if
// the check then answers differently, or the Snapshot changes.
func (x *Tool) AssertSafeToRepeat(values cli.Values) {
	x.t.Helper()
	x.unanswered = false
	if !x.dryRunsAgree(values) {
		return
	}
	first := x.firstRun(values)
	if first == nil {
		return
	}
	if !x.undoAndRunAgain(values, first.RunID()) {
		return
	}
	x.secondRun(values)
}

func (x *Tool) state() string {
	if x.snapshot == nil {
		return ""
	}
	return x.snapshot()
}

// revertError is how a revert ended when that wasn't just its steps with no
// undo, which make a revert end in an error too: a refusal, or a stop part-way.
func revertError(r *Result) error {
	if r.Err == nil || strings.Contains(r.Err.Error(), "can't be undone: no undo is declared for") {
		return nil
	}
	return r.Err
}

// stepNames lists the steps a run reached, each once, in order.
func (r *Result) stepNames() []string {
	var names []string
	for _, e := range r.Events {
		if e.Event == "step" && !slices.Contains(names, e.Step) {
			names = append(names, e.Step)
		}
	}
	return names
}

// holds fails the test with the problems a run showed, and says whether to go
// on. A step that asked and got no answer has failed the test already, and what
// follows from it isn't worth saying.
func (x *Tool) holds(r *Result, problems ...string) bool {
	x.t.Helper()
	if x.unanswered {
		return false
	}
	for _, name := range r.stepNames() {
		if r.Result(name) == engine.Parked {
			problems = []string{fmt.Sprintf("step %q parked the run; AssertSafeToRepeat can't wait. Test this process with Run and Resume.", name)}
		}
	}
	if len(problems) > 0 {
		r.fail("%s", strings.Join(problems, "\n"))
		return false
	}
	return true
}

func (x *Tool) dryRunsAgree(values cli.Values) bool {
	x.t.Helper()
	before := x.state()
	one := x.DryRun(values)
	two := x.DryRun(values)
	// A check may need what an earlier step would have made, so a dry run may
	// fail here. The two only have to agree.
	if one.Err != nil {
		x.t.Logf("the dry run before the first run failed: %v", one.Err)
	}
	names := one.stepNames()
	for _, name := range append(names, two.stepNames()...) {
		if one.Result(name) != two.Result(name) {
			return x.holds(two, fmt.Sprintf("step %q: two dry runs with nothing changed between them answered differently: its check changes something (rule 1), or the fake answers differently each time it is asked", name))
		}
	}
	if after := x.state(); after != before {
		return x.holds(two, fmt.Sprintf("a dry run changed the snapshot, so a check writes (rule 1): before %q, after %q", before, after))
	}
	return x.holds(two)
}

// firstRun is the run with nothing done. It returns nil when that run shows a
// problem.
func (x *Tool) firstRun(values cli.Values) *Result {
	x.t.Helper()
	r := x.Run(values)
	names := r.stepNames()
	if r.Err != nil {
		problem := fmt.Sprintf("the first run failed: %v", r.Err)
		for _, name := range names {
			if r.Result(name) != engine.Failed {
				continue
			}
			if msg := r.StepError(name); strings.Contains(msg, "applied, but its check still says not done") {
				problem = fmt.Sprintf("step %q failed: %s (rule 3). Look at the fake first: does it remember the apply? Then at the apply and the check.", name, msg)
			} else {
				problem = fmt.Sprintf("step %q failed on a first run with nothing done: %s", name, msg)
			}
		}
		x.holds(r, problem)
		return nil
	}

	var problems []string
	for _, exception := range []struct {
		method string
		steps  []string
	}{{"AlreadyDone", x.alreadyDone}, {"RunsAgain", x.runsAgain}, {"StaysDone", x.staysDone}} {
		for _, name := range exception.steps {
			if !slices.Contains(names, name) {
				problems = append(problems, fmt.Sprintf("%s(%q): the run has no step called %q", exception.method, name, name))
			}
		}
	}
	if !x.holds(r, problems...) {
		return nil
	}

	applied := false
	for _, name := range names {
		res, named := r.Result(name), slices.Contains(x.alreadyDone, name)
		applied = applied || res == engine.Applied
		switch {
		case res == engine.Skipped && !named:
			problems = append(problems, fmt.Sprintf("step %q: the first run found it done when it reached it, so its apply was never tried. Look at the fake first (a shell, ssh or http fake with no Func says done), then at the check (rule 2). If it is meant to be done, say AlreadyDone(%q).", name, name))
		case res != engine.Skipped && named:
			problems = append(problems, fmt.Sprintf("step %q is named AlreadyDone, but the run did not skip it (%s)", name, res))
		}
	}
	if len(problems) == 0 && !applied {
		problems = []string{"no step was applied, so this proves nothing"}
	}
	if !x.holds(r, problems...) {
		return nil
	}
	return r
}

// undoAndRunAgain reverts the first run, twice, and runs the action again to
// see that what was undone is done again.
func (x *Tool) undoAndRunAgain(values cli.Values, run string) bool {
	x.t.Helper()
	rev := x.Revert(values, run)
	var undone, noUndo, problems []string
	skipped := map[string]bool{} // the undo found nothing to undo
	for _, undo := range rev.stepNames() {
		name := strings.TrimPrefix(undo, engine.RevertPrefix)
		switch rev.Result(undo) {
		case engine.Failed:
			problems = append(problems, fmt.Sprintf("%q failed: %s", undo, rev.StepError(undo)))
		case engine.NotUndone:
			noUndo = append(noUndo, name)
		case engine.Refused:
			problems = append(problems, fmt.Sprintf("%q was answered no: AssertSafeToRepeat needs every question answered yes", undo))
		case engine.Skipped:
			skipped[name] = true
			undone = append(undone, name)
		default:
			undone = append(undone, name)
		}
	}
	if err := revertError(rev); len(problems) == 0 && err != nil {
		problems = []string{fmt.Sprintf("--revert of the first run failed: %v", err)}
	}
	if !x.holds(rev, problems...) {
		return false
	}
	for _, name := range x.staysDone {
		if !slices.Contains(undone, name) {
			problems = append(problems, fmt.Sprintf("step %q is named StaysDone, but the revert had nothing to undo for it: it has no undo, or the first run did not change it", name))
		}
	}
	if !x.holds(rev, problems...) {
		return false
	}
	if len(noUndo) > 0 {
		x.t.Logf("no undo, so no undo was tried: %s", strings.Join(noUndo, ", "))
	}
	if len(undone) == 0 {
		return true
	}

	before := x.state()
	twice := x.Revert(values, run)
	for _, name := range undone {
		undo := engine.RevertPrefix + name
		switch twice.Result(undo) {
		case engine.Skipped, engine.Confirmed:
		case engine.Failed:
			problems = append(problems, fmt.Sprintf("%q failed on a second --revert: %s", undo, twice.StepError(undo)))
		case "": // the revert was refused, or stopped before this step
			problems = append(problems, fmt.Sprintf("a second --revert never got to %q: %v", undo, twice.Err))
		default:
			problems = append(problems, fmt.Sprintf("%q applied again on a second --revert: its check doesn't say the change is undone. Look at the fake first (sqlstep.Fake with no Func says done only right after the apply), then at the undo's check.", undo))
		}
	}
	if err := revertError(twice); len(problems) == 0 && err != nil {
		problems = []string{fmt.Sprintf("a second --revert of the first run failed: %v", err)}
	}
	if after := x.state(); len(problems) == 0 && after != before {
		problems = []string{fmt.Sprintf("a second undo changed the snapshot: before %q, after %q", before, after)}
	}
	if !x.holds(twice, problems...) {
		return false
	}

	redo := x.Run(values)
	if redo.Err != nil {
		problem := fmt.Sprintf("the run after the undo failed: %v", redo.Err)
		for _, name := range redo.stepNames() {
			if redo.Result(name) == engine.Failed {
				problem = fmt.Sprintf("the run after the undo failed at step %q: %s", name, redo.StepError(name))
			}
		}
		return x.holds(redo, problem)
	}
	for _, name := range undone {
		done, stays := redo.Result(name) == engine.Skipped, slices.Contains(x.staysDone, name)
		undo := engine.RevertPrefix + name
		switch {
		case done && !stays:
			problem := fmt.Sprintf("step %q still says done after %q. Either the undo leaves what the check looks at, or the check looks at something else. If it is meant to stay done, say StaysDone(%q).", name, undo, name)
			if skipped[name] {
				problem += " The undo's own check said \"undone\" right after the step was applied: look at the undo's check first."
			}
			problems = append(problems, problem)
		case !done && stays:
			problems = append(problems, fmt.Sprintf("step %q is named StaysDone, but it was done again after %q", name, undo))
		}
	}
	return x.holds(redo, problems...)
}

func (x *Tool) secondRun(values cli.Values) {
	x.t.Helper()
	before := x.state()
	r := x.Run(values)
	asked := r.Asked()
	var problems []string
	for _, name := range r.stepNames() {
		res := r.Result(name)
		switch {
		case slices.Contains(x.runsAgain, name):
			if res == engine.Skipped {
				problems = append(problems, fmt.Sprintf("step %q is named RunsAgain, but the second run skipped it", name))
			}
		case res == engine.Skipped, res == engine.Confirmed && slices.Contains(asked, name):
		default:
			why := string(res)
			if res == engine.Failed {
				why += ": " + r.StepError(name)
			}
			problems = append(problems, fmt.Sprintf("step %q was not skipped by a second run (%s): its check doesn't find the work done. Look at the fake first (sqlstep.Fake with no Func says done only right after the apply), then at the check (rule 2). A step with no check does this; if that is meant, say RunsAgain(%q).", name, why, name))
		}
	}
	if len(problems) == 0 && r.Err != nil {
		problems = []string{fmt.Sprintf("the second run failed: %v", r.Err)}
	}
	if after := x.state(); len(problems) == 0 && len(x.runsAgain) == 0 && after != before {
		problems = []string{fmt.Sprintf("a second run changed the snapshot: before %q, after %q", before, after)}
	}
	x.holds(r, problems...)
}
