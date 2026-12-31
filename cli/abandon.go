package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"encoding/json/v2"
	"io"

	"github.com/spf13/cobra"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/lockleft"
	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// abandonAction ends the parked run of an action's directory, for --abandon:
// nobody wants it any more. The run can't be resumed, a new one may start,
// and the history says who ended it and why, on the run's own lines.
func abandonAction(cmd *cobra.Command, dir store.Dir, path []string, tgt *target, values Values, reason, change string) error {
	ctx := cmd.Context()
	name := strings.Join(path, " ")
	if tgt != nil {
		name += " on " + tgt.name
	}
	done, err := endPark(ctx, leftDir{dir, cmd.ErrOrStderr()}, tgt, values, reason, change, "")
	switch {
	case errors.Is(err, engine.ErrLocked):
		return withCode(ExitLocked, fmt.Errorf("a process holds the lock of %s: it is not parked, and --abandon waits for it to end", name))
	case errors.Is(err, engine.ErrNoPreviousRun), errors.Is(err, engine.ErrNotParked):
		return withCode(ExitUsage, fmt.Errorf("%s has no parked run to abandon", name))
	case err != nil:
		return withCode(ExitFailed, fmt.Errorf("abandon %s: %w", name, err))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "abandoned the run of %s, parked at step %s until %s\n", printable.Line(name), printable.Line(done.Step), utc(done.Due))
	return nil
}

// endPark ends the parked run of dir and records it on the run's own lines:
// who, why, and how (by is "" for --abandon, "--revert" for the revert that
// undoes the run).
func endPark(ctx context.Context, dir store.Dir, tgt *target, values Values, reason, change, by string) (*engine.Abandoned, error) {
	done, err := engine.Abandon(ctx, dir)
	if err != nil {
		return nil, err
	}
	return done, recordParkEnd(ctx, dir, tgt, values, reason, change, by, *done)
}

// recordParkEnd writes the end of a parked run on its own lines.
func recordParkEnd(ctx context.Context, dir store.Dir, tgt *target, values Values, reason, change, by string, done engine.Abandoned) error {
	what := "abandoned the run"
	if by != "" {
		what = "ended the park of the run by " + by
	}
	line := auditLine{
		User: operator(), Params: values, Reason: reason, Change: change, RunID: done.RunID, Note: by,
		Error: fmt.Sprintf("%s %s, parked at step %q until %s", operator(), what, done.Step, utc(done.Due)),
	}
	if tgt != nil {
		line.Target = tgt.name
	}
	if err := writeAbandon(ctx, dir, line); err != nil {
		return fmt.Errorf("the parked run was ended, but that couldn't be recorded in the history: %w", err)
	}
	return nil
}

// writeAbandon records the end of a parked run on the run's own lines: the
// result is "abandoned".
func writeAbandon(ctx context.Context, dir store.Dir, line auditLine) error {
	line.Time = now().UTC()
	line.Run, line.Result = "end", "abandoned"
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	a, err := dir.Audit().Appender(ctx, line.RunID)
	if err != nil {
		return err
	}
	return errors.Join(a.Append(data), a.Close())
}

// parkedReverts is the run that the parked run in dir undoes, when it is a
// revert.
func parkedReverts(ctx context.Context, dir store.Dir) string {
	data, err := dir.LoadState(ctx)
	if err != nil {
		return ""
	}
	var st struct {
		Reverts string `json:"reverts"`
	}
	if json.Unmarshal(data, &st) != nil {
		return ""
	}
	return st.Reverts
}

// parkedRunID is the ID of the run the state of dir holds, when it is parked,
// and "" when it isn't.
func parkedRunID(ctx context.Context, dir store.Dir) string {
	data, err := dir.LoadState(ctx)
	if err != nil {
		return ""
	}
	var st struct {
		RunID  string `json:"run_id"`
		Parked *struct {
			Step string `json:"step"`
		} `json:"parked"`
	}
	if json.Unmarshal(data, &st) != nil || st.Parked == nil {
		return ""
	}
	return st.RunID
}

// leftDir is a Dir whose locks warn on warn when one may be left: Abandon takes
// its own and has nowhere to say it.
type leftDir struct {
	store.Dir
	warn io.Writer
}

func (d leftDir) Lock(ctx context.Context) (store.Lease, error) {
	l, err := d.Dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	return leftLease{l, d.warn}, nil
}

type leftLease struct {
	store.Lease
	warn io.Writer
}

func (l leftLease) Close() error {
	lockleft.Close(l.Lease, l.warn)
	return nil
}
