package processtest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/processtest"
	"github.com/PMGCorp/zoidberg/sqlstep"
)

type fnStep struct {
	name  string
	check func(env *engine.Env) (bool, error)
	apply func(env *engine.Env) error
}

func (s fnStep) Name() string { return s.name }

func (s fnStep) Check(_ context.Context, env *engine.Env) (bool, error) { return s.check(env) }

func (s fnStep) Apply(_ context.Context, env *engine.Env) error { return s.apply(env) }

// noCheck is a step that has no check, as a shell step without one.
type noCheck struct{ fnStep }

func (noCheck) Lint() []engine.Finding { return []engine.Finding{{Rule: engine.RuleNoCheck}} }

// sets is an honest step: done when *v is want, which its apply makes so.
func sets(name string, v *bool, want bool) fnStep {
	return fnStep{name, func(*engine.Env) (bool, error) { return *v == want, nil }, func(*engine.Env) error { *v = want; return nil }}
}

func says(name string, done bool) fnStep {
	return fnStep{name, func(*engine.Env) (bool, error) { return done, nil }, func(*engine.Env) error { return nil }}
}

// made is an honest step with an honest undo.
func made(name string) engine.Step {
	v := new(bool)
	return engine.Undo(sets(name, v, true), sets("remove", v, false))
}

// repeat runs AssertSafeToRepeat on the steps and returns what it said.
func repeat(t *testing.T, set func(*processtest.Tool), steps ...engine.Step) string {
	t.Helper()
	return repeatAction(t, set, action(steps...))
}

func repeatAction(t *testing.T, set func(*processtest.Tool), act cli.Action) string {
	t.Helper()
	rec := &recorder{TB: t}
	tool := processtest.New(rec, act)
	if set != nil {
		set(tool)
	}
	tool.AssertSafeToRepeat(nil)
	return strings.Join(rec.msgs, "\n---\n")
}

func TestSafeToRepeatPasses(t *testing.T) {
	var ran, charged, refunded bool
	log := []string{}
	notify := noCheck{fnStep{"notify", func(*engine.Env) (bool, error) { return false, nil }, func(*engine.Env) error { log = append(log, "sent"); return nil }}}
	refund := engine.Undo(
		// Done once charged, refunded or not.
		sets("charge", &charged, true),
		sets("refund", &refunded, true))

	scoped := engine.Scope("db", "database create", "1", nil, []engine.Step{made("create"), made("grant")})

	var racked, unracked, ordered, started bool
	rack := &engine.Manual{
		StepName: "rack", Instruction: "rack the disk",
		Done: func(context.Context, *engine.Env) (bool, error) { return racked, nil },
		Undo: sets("unrack", &unracked, true),
	}
	order := engine.Undo(sets("order", &ordered, true), sets("cancel", &ordered, false))

	polls := 0
	wait := engine.WaitUntilDone("wait", "the job is finished", func(context.Context, *engine.Env) (bool, error) {
		if !started {
			return false, nil
		}
		polls++
		return polls >= 3, nil
	}, engine.Limits{Poll: time.Minute, Within: time.Hour})

	for name, got := range map[string]string{
		"an undo": repeat(t, nil, made("a"), made("b")),
		"no undo": repeat(t, nil, sets("a", &ran, true), made("b")),
		"a gate":  repeat(t, func(x *processtest.Tool) { x.Answer("go", true) }, &engine.Gate{StepName: "go"}, made("a")),
		"scoped":  repeat(t, nil, scoped...),
		"manual":  repeat(t, func(x *processtest.Tool) { x.Answer("rack", true).Answer("undo rack", true) }, order, rack),
		"waits":   repeat(t, func(x *processtest.Tool) { x.FastWaits() }, sets("start", &started, true), wait),
		"stays":   repeat(t, func(x *processtest.Tool) { x.StaysDone("charge") }, refund),
		"runs again": repeat(t, func(x *processtest.Tool) {
			x.RunsAgain("notify").Snapshot(func() string { return strings.Join(log, ",") })
		}, made("a"), notify),
		"already": repeat(t, func(x *processtest.Tool) { x.AlreadyDone("look") }, says("look", true), made("a")),
	} {
		if got != "" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A step with an undo that needs what an earlier step found.
func TestSafeToRepeatWithOutputs(t *testing.T) {
	steps := func(undoWorks bool) []engine.Step {
		var exists, granted bool
		find := fnStep{"create",
			func(env *engine.Env) (bool, error) {
				if exists {
					env.SetOutput("id", "7")
				}
				return exists, nil
			},
			func(env *engine.Env) error { exists = true; env.SetOutput("id", "7"); return nil }}
		needs := func(env *engine.Env, v bool) (bool, error) {
			_, err := env.Output("create", "id")
			return v, err
		}
		grant := fnStep{"grant",
			func(env *engine.Env) (bool, error) { return needs(env, granted) },
			func(*engine.Env) error { granted = true; return nil }}
		revoked := false
		revoke := fnStep{"revoke",
			func(*engine.Env) (bool, error) { return revoked, nil },
			func(*engine.Env) error {
				revoked = true
				granted = !undoWorks
				return nil
			}}
		return []engine.Step{find, engine.Undo(grant, revoke)}
	}
	if got := repeat(t, nil, steps(true)...); got != "" {
		t.Error(got)
	}
	if got := repeat(t, nil, steps(false)...); !strings.Contains(got, `step "grant" still says done after "undo grant"`) {
		t.Error(got)
	}
}

func TestSafeToRepeatSaysWhatBreaks(t *testing.T) {
	calls := func() fnStep {
		n := 0
		return fnStep{"counts", func(*engine.Env) (bool, error) { n++; return n > 1, nil }, func(*engine.Env) error { return nil }}
	}
	var log []string
	writes := func() engine.Step {
		v := false
		return fnStep{"writes", func(*engine.Env) (bool, error) { log = append(log, "read"); return v, nil }, func(*engine.Env) error { v = true; return nil }}
	}
	logged := func(x *processtest.Tool) { x.Snapshot(func() string { return strings.Join(log, ",") }) }
	broken := fnStep{"broken", func(*engine.Env) (bool, error) { return false, nil }, func(*engine.Env) error { return errors.New("no route") }}

	// v is made and removed honestly unless a case says otherwise.
	undone := func(undo func(v *bool) engine.Step) engine.Step {
		v := new(bool)
		return engine.Undo(sets("make", v, true), undo(v))
	}
	var written bool
	failingUndo := func(*bool) engine.Step {
		return fnStep{"remove", func(*engine.Env) (bool, error) { return false, nil }, func(*engine.Env) error { return errors.New("locked") }}
	}
	// The undo is done right after its apply and never again, as with a
	// sqlstep.Fake that has no Func.
	forgetfulUndo := func(*bool) engine.Step { return forgets() }
	answers := func(step string, yes bool) func(*processtest.Tool) {
		return func(x *processtest.Tool) { x.Answer(step, yes) }
	}
	manualUndo := undone(func(*bool) engine.Step {
		return fnStep{"remove", func(*engine.Env) (bool, error) { return true, nil }, func(*engine.Env) error { return nil }}
	})
	var by bool
	byHand := engine.Undo(sets("make", &by, true), &engine.Manual{StepName: "remove", Instruction: "remove it"})

	// Its apply works once.
	once := func() engine.Step {
		v, applies := new(bool), 0
		apply := func(*engine.Env) error {
			if applies++; applies > 1 {
				return errors.New("the name is taken")
			}
			*v = true
			return nil
		}
		return engine.Undo(fnStep{"create", func(*engine.Env) (bool, error) { return *v, nil }, apply}, sets("remove", v, false))
	}
	// Its undo's check can't tell from the third time it is asked.
	cantTell := func(v *bool) engine.Step {
		n := 0
		return fnStep{"remove",
			func(*engine.Env) (bool, error) {
				if n++; n > 2 {
					return false, errors.New("no answer")
				}
				return !*v, nil
			},
			func(*engine.Env) error { *v = false; return nil }}
	}
	// Looks, and writes a line each time it finds the work done.
	writesWhenDone := func(name string, v *bool, want bool) fnStep {
		s := sets(name, v, want)
		s.check = func(*engine.Env) (bool, error) {
			if *v == want {
				log = append(log, "read")
			}
			return *v == want, nil
		}
		return s
	}

	// Its check can't tell from the fifth time it is asked: the second run.
	laterCantTell := func() engine.Step {
		s, n := sets("kept", new(bool), true), 0
		check := s.check
		s.check = func(env *engine.Env) (bool, error) {
			if n++; n > 4 {
				return false, errors.New("no answer")
			}
			return check(env)
		}
		return s
	}

	for name, c := range map[string]struct {
		set   func(*processtest.Tool)
		steps []engine.Step
		want  string
	}{
		"dry runs differ":          {nil, []engine.Step{calls()}, `step "counts": two dry runs with nothing changed between them answered differently`},
		"a check writes":           {logged, []engine.Step{writes()}, `a dry run changed the snapshot, so a check writes (rule 1)`},
		"rule 3":                   {nil, []engine.Step{says("never", false)}, `step "never" failed: applied, but its check still says not done (rule 3)`},
		"apply fails":              {nil, []engine.Step{broken}, `step "broken" failed on a first run with nothing done: no route`},
		"done early":               {nil, []engine.Step{says("always", true)}, `step "always": the first run found it done when it reached it`},
		"named but applied":        {func(x *processtest.Tool) { x.AlreadyDone("a") }, []engine.Step{made("a")}, `step "a" is named AlreadyDone, but the run did not skip it (applied)`},
		"unknown AlreadyDone":      {func(x *processtest.Tool) { x.AlreadyDone("typo") }, []engine.Step{made("a")}, `AlreadyDone("typo"): the run has no step called "typo"`},
		"unknown RunsAgain":        {func(x *processtest.Tool) { x.RunsAgain("typo") }, []engine.Step{made("a")}, `RunsAgain("typo"): the run has no step called "typo"`},
		"unknown StaysDone":        {func(x *processtest.Tool) { x.StaysDone("typo") }, []engine.Step{made("a")}, `StaysDone("typo"): the run has no step called "typo"`},
		"nothing applied":          {func(x *processtest.Tool) { x.AlreadyDone("look") }, []engine.Step{says("look", true)}, `no step was applied, so this proves nothing`},
		"parks":                    {nil, []engine.Step{made("a"), engine.WaitFor("cool-down", time.Hour)}, `step "cool-down" parked the run`},
		"a gate answered no":       {answers("go", false), []engine.Step{&engine.Gate{StepName: "go"}, made("a")}, `the first run failed`},
		"undo fails":               {nil, []engine.Step{undone(failingUndo)}, `"undo make" failed: locked`},
		"undo refused":             {answers("undo make", false), []engine.Step{byHand}, `"undo make" was answered no`},
		"undo applies again":       {nil, []engine.Step{undone(forgetfulUndo), sets("kept", new(bool), true)}, `"undo make" applied again on a second --revert`},
		"undo check says undone":   {nil, []engine.Step{manualUndo}, `The undo's own check said "undone" right after the step was applied`},
		"undo leaves it":           {nil, []engine.Step{undone(func(*bool) engine.Step { return sets("remove", new(bool), true) })}, `step "make" still says done after "undo make"`},
		"StaysDone done again":     {func(x *processtest.Tool) { x.StaysDone("a") }, []engine.Step{made("a")}, `step "a" is named StaysDone, but it was done again after "undo a"`},
		"StaysDone with no undo":   {func(x *processtest.Tool) { x.StaysDone("kept") }, []engine.Step{sets("kept", new(bool), true)}, `step "kept" is named StaysDone, but the revert had nothing to undo`},
		"not skipped":              {nil, []engine.Step{forgets()}, `step "forgets" was not skipped by a second run (applied): its check doesn't find the work done. Look at the fake first (sqlstep.Fake`},
		"run after the undo fails": {nil, []engine.Step{once()}, `the run after the undo failed at step "create": the name is taken`},
		"second revert fails":      {nil, []engine.Step{undone(cantTell)}, `"undo make" failed on a second --revert: no answer`},
		"second undo writes":       {logged, []engine.Step{engine.Undo(sets("make", &written, true), writesWhenDone("remove", &written, false))}, `a second undo changed the snapshot`},
		"second run writes":        {logged, []engine.Step{writesWhenDone("kept", new(bool), true)}, `a second run changed the snapshot`},
		"second run fails":         {nil, []engine.Step{laterCantTell()}, `step "kept" was not skipped by a second run (failed: no answer)`},
		"RunsAgain skipped":        {func(x *processtest.Tool) { x.RunsAgain("a") }, []engine.Step{sets("a", new(bool), true)}, `step "a" is named RunsAgain, but the second run skipped it`},
		"scoped":                   {nil, engine.Scope("db", "database create", "1", nil, []engine.Step{says("create", true)}), `step "db/create": the first run found it done`},
	} {
		t.Run(name, func(t *testing.T) {
			log = nil
			if got := repeat(t, c.set, c.steps...); !strings.Contains(got, c.want) || strings.Contains(got, "\n---\n") {
				t.Errorf("want one failure with %q, got:\n%s", c.want, got)
			}
		})
	}
}

// forgets is done right after its apply and never again, as a step is whose
// sqlstep.Fake has no Func.
func forgets() engine.Step {
	return &sqlstep.Step{StepName: "forgets", CheckQuery: sqlstep.Query{SQL: "SELECT 1"}, ApplyQuery: sqlstep.Query{SQL: "UPDATE t SET a = 1"}, Exec: &sqlstep.Fake{}}
}

// An action with a step that has no undo ends every revert in an error, which
// must not hide a second revert that is refused.
func TestSafeToRepeatASecondRevertThatIsRefused(t *testing.T) {
	read, refuse := 0, false
	steps := []engine.Step{made("a"), sets("kept", new(bool), true)}
	act := cli.Action{Name: "ship", Build: func(cli.Values) ([]engine.Step, error) {
		if refuse {
			return nil, errors.New("not today")
		}
		return steps, nil
	}}
	// The snapshot is read twice around the dry runs and then right before the
	// second revert.
	got := repeatAction(t, func(x *processtest.Tool) {
		x.Snapshot(func() string { read++; refuse = read == 3; return "" })
	}, act)
	if !strings.Contains(got, `a second --revert never got to "undo a"`) || !strings.Contains(got, "not today") {
		t.Error(got)
	}
}

// A first revert that is refused is a failure, with a step that has no undo too.
func TestSafeToRepeatARevertThatIsRefused(t *testing.T) {
	refuse, done := false, false
	last := fnStep{"kept", func(*engine.Env) (bool, error) { return done, nil }, func(*engine.Env) error { done, refuse = true, true; return nil }}
	got := repeatAction(t, nil, cli.Action{Name: "ship", Build: func(cli.Values) ([]engine.Step, error) {
		if refuse {
			return nil, errors.New("not today")
		}
		return []engine.Step{made("a"), last}, nil
	}})
	if !strings.Contains(got, "--revert of the first run failed") || !strings.Contains(got, "not today") {
		t.Error(got)
	}
}

// A second run that is refused before any step is a failure too.
func TestSafeToRepeatASecondRunThatIsRefused(t *testing.T) {
	read, refuse := 0, false
	step := sets("kept", new(bool), true)
	got := repeatAction(t, func(x *processtest.Tool) {
		// The third read is right before the second run, with nothing to undo.
		x.Snapshot(func() string { read++; refuse = read == 3; return "" })
	}, cli.Action{Name: "ship", Build: func(cli.Values) ([]engine.Step, error) {
		if refuse {
			return nil, errors.New("not today")
		}
		return []engine.Step{step}, nil
	}})
	if !strings.Contains(got, "the second run failed") || !strings.Contains(got, "not today") {
		t.Error(got)
	}
}

// A dry run that fails is not a failure: a check may need what an earlier step
// would have made.
func TestSafeToRepeatADryRunThatFails(t *testing.T) {
	var made, filled bool
	fill := sets("fill", &filled, true)
	check := fill.check
	fill.check = func(env *engine.Env) (bool, error) {
		if !made {
			return false, errors.New("there is nothing to fill yet")
		}
		return check(env)
	}
	if got := repeat(t, nil, sets("make", &made, true), fill); got != "" {
		t.Error(got)
	}
}

// A gate the test gave no answer for says so, and nothing else.
func TestSafeToRepeatWithNoAnswer(t *testing.T) {
	got := repeat(t, nil, &engine.Gate{StepName: "go"}, made("a"))
	if !strings.Contains(got, `step "go" asked and the test gave no answer`) || strings.Contains(got, "\n---\n") {
		t.Error(got)
	}
}
