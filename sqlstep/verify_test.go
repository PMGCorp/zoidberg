package sqlstep

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func verifyStep(db Executor) *Step {
	return &Step{StepName: "x", CheckQuery: Query{SQL: "SELECT 1"}, ApplyQuery: Query{SQL: "INSERT"}, Exec: db}
}

// A statement that succeeds and changes nothing is caught by the check after it.
func TestVerifyAnApplyThatDidNothingFails(t *testing.T) {
	db := &Fake{Func: func(Call) (bool, error) { return false, nil }}
	err := (&engine.Runner{Steps: []engine.Step{verifyStep(db)}}).Run(t.Context(), &engine.Env{Out: io.Discard})
	if se, ok := errors.AsType[*engine.StepError](err); !ok || se.Phase != "verify" || !strings.Contains(err.Error(), "applied, but its check still says not done") {
		t.Fatalf("err = %v", err)
	}
}

// A Fake with no Func says every statement worked, so the check after one finds
// its row: the call is recorded, and marked.
func TestVerifyADefaultFakeFindsWhatItsStatementMade(t *testing.T) {
	db := &Fake{}
	if err := (&engine.Runner{Steps: []engine.Step{verifyStep(db)}}).Run(t.Context(), &engine.Env{Out: io.Discard}); err != nil {
		t.Fatal(err)
	}
	calls := db.Calls()
	if len(calls) != 3 || calls[0].Rechecking || calls[1].Exists || !calls[2].Exists || !calls[2].Rechecking {
		t.Errorf("calls = %+v, want a check, the statement, and the marked check", calls)
	}
	// Outside a run, the same Fake still finds no row.
	if ok, _ := db.Exists(context.Background(), "SELECT 1"); ok {
		t.Error("a default Fake found a row outside a recheck")
	}
}
