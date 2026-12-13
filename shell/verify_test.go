package shell

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func verifyRun(t *testing.T, steps ...engine.Step) error {
	return (&engine.Runner{Steps: steps}).Run(t.Context(), &engine.Env{Out: io.Discard})
}

// A command that exits 0 and changes nothing is caught by the check after it.
func TestVerifyAnApplyThatDidNothingFails(t *testing.T) {
	fake := &Fake{Func: func(argv []string) ([]byte, []byte, error) {
		if argv[0] == "check" {
			return nil, nil, &ExitError{Argv: argv, Code: 1}
		}
		return nil, nil, nil
	}}
	err := verifyRun(t, &Step{StepName: "x", CheckArgv: []string{"check"}, ApplyArgv: []string{"apply"}, Exec: fake})
	if se, ok := errors.AsType[*engine.StepError](err); !ok || se.Phase != "verify" || !strings.Contains(err.Error(), "applied, but its check still says not done") {
		t.Fatalf("err = %v", err)
	}
	if n := len(fake.Calls()); n != 3 {
		t.Errorf("%d commands, want check, apply, check", n)
	}
}

// A step with no check is not read back: its check says not done by design.
// This goes through a revert and through a composed action, which rename it.
func TestVerifyAStepWithNoCheckIsNotReadBackWhenRenamed(t *testing.T) {
	fake := &Fake{}
	undo := &Step{StepName: "u", ApplyArgv: []string{"undo"}, Exec: fake}
	a := engine.Undo(&Step{StepName: "a", CheckArgv: []string{"check"}, ApplyArgv: []string{"apply"}, Exec: &Fake{}}, undo)
	if err := verifyRun(t, engine.Revert([]engine.Step{a}, []string{"a"})...); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if calls := fake.Calls(); len(calls) != 1 || calls[0][0] != "undo" {
		t.Errorf("the undo ran %q, want one apply and no check", calls)
	}
	inner := &Fake{}
	in := &Step{StepName: "i", ApplyArgv: []string{"apply"}, Exec: inner}
	if err := verifyRun(t, engine.Scope("outer", "p", "1", nil, []engine.Step{in})...); err != nil {
		t.Fatalf("composed: %v", err)
	}
	if calls := inner.Calls(); len(calls) != 1 {
		t.Errorf("the composed step ran %q, want one apply and no check", calls)
	}
}
