package sshexec

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// A remote command that exits 0 and changes nothing is caught by the check after it.
func TestVerifyAnApplyThatDidNothingFails(t *testing.T) {
	fake := &Fake{Func: func(command string) ([]byte, []byte, error) {
		if strings.HasPrefix(command, "check") {
			return nil, nil, &ExitError{Command: command, Code: 1}
		}
		return nil, nil, nil
	}}
	s := &Step{StepName: "x", CheckCommand: "check", ApplyCommand: "apply", Exec: fake}
	err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{Out: io.Discard})
	if se, ok := errors.AsType[*engine.StepError](err); !ok || se.Phase != "verify" || !strings.Contains(err.Error(), "applied, but its check still says not done") {
		t.Fatalf("err = %v", err)
	}
	if n := len(fake.Calls()); n != 3 {
		t.Errorf("%d commands, want check, apply, check", n)
	}
}
