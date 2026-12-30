package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// errNotDoneAfterApply is what a step fails with when its Check, run again
// after its Apply returned nil, still says the work is not done.
var errNotDoneAfterApply = errors.New("applied, but its check still says not done")

// checkNamer is a step whose check is worth naming when it still says not done
// after the step was applied: a script's undo, which runs under the name of the
// step it undoes, so the step's name doesn't say what looked.
type checkNamer interface{ CheckName() string }

// notDone is errNotDoneAfterApply, naming s's check when s names it.
func notDone(s Step) error {
	for {
		switch v := s.(type) {
		case *wrapped:
			s = v.Step
		case named:
			s = v.Step
		default:
			if c, ok := s.(checkNamer); ok {
				return fmt.Errorf("%w (%s)", errNotDoneAfterApply, c.CheckName())
			}
			return errNotDoneAfterApply
		}
	}
}

// verifies says the runner runs s's Check again after its Apply: it does,
// unless the step's limits say not to (NoVerify) or the step has no check to
// read the effect back with: a step that says so (a no-check finding) has a
// Check that always answers "not done", and one whose check is its change
// (a check-is-apply finding) would make the change a second time.
func verifies(s Step, l Limits) bool {
	if l.NoVerify {
		return false
	}
	return !lintSays(s, RuleNoCheck) && !checkIsApply(s)
}

// checkIsApply says s's Check is its change, so it may have made part of it.
func checkIsApply(s Step) bool { return lintSays(s, RuleCheckIsApply) }

func lintSays(s Step, rule string) bool {
	return slices.ContainsFunc(LintOf(s), func(f Finding) bool { return f.Rule == rule })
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
