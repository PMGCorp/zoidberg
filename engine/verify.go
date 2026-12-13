package engine

import (
	"context"
	"errors"
)

// errNotDoneAfterApply is what a step fails with when its Check, run again
// after its Apply returned nil, still says the work is not done.
var errNotDoneAfterApply = errors.New("applied, but its check still says not done")

// verifies says the runner runs s's Check again after its Apply: it does,
// unless the step's limits say not to (NoVerify) or the step has no check to
// read the effect back with: a step that says so (a no-check finding) has a
// Check that always answers "not done", and one whose check is its change
// (a check-is-apply finding) would make the change a second time.
func verifies(s Step, l Limits) bool {
	if l.NoVerify {
		return false
	}
	for _, f := range LintOf(s) {
		if f.Rule == RuleNoCheck || f.Rule == RuleCheckIsApply {
			return false
		}
	}
	return true
}

type recheckKey struct{}

// Rechecking says the Check it was given ctx for is the one the runner makes
// after a step's Apply, to read the effect back. A fake executor with no
// answers of its own uses it to say "done" then, as it already says every
// apply worked; a fake with a function of its own can read it too.
func Rechecking(ctx context.Context) bool {
	v, _ := ctx.Value(recheckKey{}).(bool)
	return v
}
