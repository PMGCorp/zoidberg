package sqlstep_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/sqlstep"
)

// onlyExecutor is an Executor that can't read values.
type onlyExecutor struct{ sqlstep.Executor }

func TestValue(t *testing.T) {
	q := sqlstep.Query{SQL: "SELECT lag FROM replicas WHERE name = $1", Args: []any{"db-2"}}
	answer := errors.New("")
	db := &sqlstep.Fake{ValueFunc: func(c sqlstep.Call) (string, error) {
		if c.Args[0] != "db-2" || !c.Value || c.Exists {
			return "", fmt.Errorf("unexpected call %+v", c)
		}
		return "3", answer
	}}
	for _, answer = range []error{sqlstep.ErrNoRow, sqlstep.ErrNull} {
		// Whatever a ValueExecutor returns beside an error is dropped.
		if got, err := sqlstep.Value(t.Context(), db, q); got != "" || !errors.Is(err, answer) {
			t.Errorf("Value = %q, %v; want \"\", %v", got, err, answer)
		}
	}
	answer = nil
	if got, err := sqlstep.Value(t.Context(), db, q); err != nil || got != "3" {
		t.Errorf("Value = %q, %v; want 3", got, err)
	}
	if calls := db.Calls(); len(calls) != 3 || calls[0].SQL != q.SQL || !slices.Equal(calls[0].Args, q.Args) {
		t.Errorf("calls = %+v", calls)
	}

	// A Fake that was given no value doesn't invent one, whatever its Func.
	for _, f := range []*sqlstep.Fake{{}, {Func: func(sqlstep.Call) (bool, error) { return true, nil }}} {
		if got, err := sqlstep.Value(t.Context(), f, q); got != "" || err == nil || !strings.Contains(err.Error(), "no ValueFunc") {
			t.Errorf("Value with no ValueFunc = %q, %v", got, err)
		}
	}
	for _, tt := range []struct {
		exec sqlstep.Executor
		says string
	}{
		{nil, "no SQL executor"},
		{onlyExecutor{db}, "has no Value method"},
	} {
		if got, err := sqlstep.Value(t.Context(), tt.exec, q); got != "" || err == nil || !strings.Contains(err.Error(), tt.says) {
			t.Errorf("Value = %q, %v; want %q", got, err, tt.says)
		}
	}
}

// A test of a process gives the Fake the value its gate shows.
func ExampleFake_value() {
	replica := &sqlstep.Fake{ValueFunc: func(sqlstep.Call) (string, error) { return "3", nil }}
	lag, err := sqlstep.Value(context.Background(), replica, sqlstep.Query{SQL: "SELECT lag_seconds FROM replica_status"})
	fmt.Println(lag, err)
	// Output: 3 <nil>
}
