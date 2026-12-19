package engine

import (
	"context"
	"fmt"
	"strings"
)

// WaitUntilDone returns a step that only waits: it is done when check says so,
// and the run looks again every l.Poll for up to l.Within until then. It changes
// nothing, so it has no Apply to write. checks says in a few words what is
// waited for ("the Deployment's replicas are updated and available"); a tool's
// generated docs show it as the step's check, with "apply: none, the run waits
// for it".
//
// l must have Poll and Within, and WaitUntilDone panics without them, as Limit
// does for one of the two, because a wait that cannot wait would fail only when
// the run reached it. Attempts, Timeout and Park work as they do for any step
// with Poll (see [Limits]); NoVerify means nothing and panics. A step of yours
// that has other work to do keeps its own Apply and is given the limits with
// [Limit].
func WaitUntilDone(name, checks string, check func(ctx context.Context, env *Env) (bool, error), l Limits) Step {
	if check == nil {
		panic(fmt.Sprintf("engine: step %q: WaitUntilDone needs a check", name))
	}
	if strings.ContainsAny(checks, "\r\n") {
		panic(fmt.Sprintf("engine: step %q: what a wait checks is one line", name))
	}
	if l.Poll <= 0 || l.Within <= 0 {
		panic(fmt.Sprintf("engine: step %q: a step that waits needs Poll and Within: %+v", name, l))
	}
	return Limit(&pollStep{name: name, checks: checks, check: check}, l)
}

// pollStep is the step WaitUntilDone wraps: a check, and an Apply the runner
// never calls for a step with Poll.
type pollStep struct {
	name, checks string
	check        func(ctx context.Context, env *Env) (bool, error)
}

func (s *pollStep) Name() string { return s.name }

func (s *pollStep) Check(ctx context.Context, env *Env) (bool, error) { return s.check(ctx, env) }

// Apply is only called by a runner that doesn't know the step waits, such as
// one seeing it through a wrapper it can't look into: it fails rather than
// report a wait as done.
func (s *pollStep) Apply(context.Context, *Env) error {
	return fmt.Errorf("step %q only waits for its check, and something hid that from the runner: it was not skipped", s.name)
}

// Doc says what the step waits for.
func (s *pollStep) Doc() string {
	if s.checks == "" {
		return "check: the step's own check says done\napply: none, the run waits for it"
	}
	return "check: " + s.checks + "\napply: none, the run waits for it"
}
