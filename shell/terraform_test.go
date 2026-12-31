package shell_test

import (
	"io"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/shell"
)

// The step docs/comparison.md shows.
var applyInfrastructure = &shell.Step{
	StepName:    "apply-infrastructure",
	CheckArgv:   []string{"terraform", "-chdir=infra", "plan", "-input=false", "-detailed-exitcode", "-out=tf.plan"},
	ApplyArgv:   []string{"terraform", "-chdir=infra", "apply", "-input=false", "tf.plan"},
	NotDoneExit: []int{2},
}

// terraform plan -detailed-exitcode exits 2 for changes and 1 for an error.
func TestTheTerraformStepOfTheComparisonPage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plans []int // the exit code of each plan, in order
		calls int
		fails bool
	}{
		{"nothing to change", []int{0}, 1, false},
		{"changes are applied", []int{2, 0}, 3, false},
		{"an error stops before the apply", []int{1}, 1, true},
		{"changes left after the apply", []int{2, 2}, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plans := tc.plans
			fake := &shell.Fake{Func: func(argv []string) ([]byte, []byte, error) {
				if argv[2] != "plan" || len(plans) == 0 {
					return nil, nil, nil
				}
				code := plans[0]
				plans = plans[1:]
				if code == 0 {
					return nil, nil, nil
				}
				return nil, nil, &shell.ExitError{Argv: argv, Code: code}
			}}
			st := *applyInfrastructure
			st.Exec = fake
			err := (&engine.Runner{Steps: []engine.Step{&st}}).Run(t.Context(), &engine.Env{Out: io.Discard})
			if (err != nil) != tc.fails {
				t.Errorf("err = %v", err)
			}
			if got := fake.Calls(); len(got) != tc.calls {
				t.Errorf("ran %q, want %d commands", got, tc.calls)
			}
		})
	}
}
