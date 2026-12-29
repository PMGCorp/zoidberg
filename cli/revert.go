package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// revert is what a revert of one run needs: its full ID, the steps that
// undo it, and the steps that failed in it, which it can't undo.
type revert struct {
	id     string
	steps  []engine.Step
	failed []string
	// found are steps a resume found done that the run may have done itself,
	// declined the manual steps answered no, and cut those that may have been
	// applying when the run stopped with no end line: it can't undo these either.
	found, declined, cut []string
	// lost is set when the run stopped with no end line and the tool's steps
	// now aren't the ones it had, so which was applying can't be told. last is the
	// step it finished last then.
	lost bool
	last string
	// unended is set when the run's last invocation has no end line, and lock
	// is what the run's lock said before the log was read.
	unended bool
	lock    lockState
	// marked are the steps an operator marked done by hand: the run didn't change them.
	marked []string
	// unfinished is set when the run didn't end well: it failed, or was killed.
	unfinished bool
}

// resolveRun gives the ID of the run in an audit log that run is the ID or the
// start of.
func resolveRun(ctx context.Context, audit store.Audit, run string) (string, error) {
	var ids []string
	err := audit.Read(ctx, func(line store.Line) bool {
		var l struct {
			RunID string `json:"run_id"`
		}
		if json.Unmarshal(line.Data, &l) == nil && strings.HasPrefix(l.RunID, run) && !slices.Contains(ids, l.RunID) {
			ids = append(ids, l.RunID)
		}
		return true
	})
	if errors.Is(err, store.ErrNotExist) {
		return "", fmt.Errorf("no run %q", run)
	}
	if err != nil {
		return "", err
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no run %q", run)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%q is the start of %d runs' IDs; give more of it", run, len(ids))
}

// revertOf finds what run changed in the action's audit log in dir and returns
// the steps that undo it, from the action's own steps. It returns nil steps
// when the run changed nothing. o has the version and target of the run.
func revertOf(ctx context.Context, dir store.Dir, run string, steps []engine.Step, o engine.Options) (*revert, error) {
	audit := dir.Audit()
	id, err := resolveRun(ctx, audit, run)
	if err != nil {
		return nil, fmt.Errorf("%w in this action's history for this target and these values (runs lists them)", err)
	}
	// Asked before the log is read: a run that has no end line and no lock
	// now had stopped, and isn't one that ended in between.
	lock := lockUnknown
	switch err := dir.Held(ctx); {
	case err == nil:
		lock = lockFree
	case errors.Is(err, store.ErrLocked):
		// The lock is this run's only if the state is; another run's means
		// this one had stopped.
		switch stateRunID(ctx, dir) {
		case id:
			lock = lockHeld
		case "":
		default:
			lock = lockFree
		}
	}
	changes, err := engine.ChangesOf(ctx, audit, id)
	if err != nil {
		return nil, err
	}
	if changes.Reverts != "" {
		return nil, fmt.Errorf("run %s was itself a revert of run %s: to do it again, run the action", id, changes.Reverts)
	}
	if len(changes.Later) > 0 {
		l := changes.Later[0]
		return nil, fmt.Errorf("run %s changed %s after run %s, so undoing run %s now would undo that change; revert run %s instead",
			short(l.ID), strings.Join(l.Steps, ", "), short(id), short(id), short(l.ID))
	}
	rv := &revert{id: id, steps: engine.Revert(steps, changes.Changed), marked: changes.MarkedDone, unfinished: changes.Result != "ok", unended: changes.Unended, lock: lock}
	// What the run had as steps: the action's, with the gate of a target that
	// asks for a yes first.
	ran := asRan(o.Version, steps, o.Target, changes.Process)
	var doubt []string
	if ran != nil {
		doubt = changes.InProgress(ran)
	} else if len(changes.Cut) > 0 {
		rv.lost = true
		if done := changes.Cut[len(changes.Cut)-1]; len(done) > 0 {
			rv.last = done[len(done)-1]
		}
	}
	// One note a step. A step the run changed is undone, and one marked done
	// has its own note.
	told := slices.Concat(changes.Changed, changes.MarkedDone)
	tell := func(to *[]string, step string) {
		if !slices.Contains(told, step) {
			told = append(told, step)
			*to = append(*to, step)
		}
	}
	for _, step := range changes.Skipped {
		if slices.Contains(changes.Failed, step) || slices.Contains(changes.Declined, step) || slices.Contains(doubt, step) {
			tell(&rv.found, step)
		}
	}
	for _, step := range changes.Declined {
		tell(&rv.declined, step)
	}
	for _, step := range changes.Failed {
		tell(&rv.failed, step)
	}
	for _, step := range doubt {
		tell(&rv.cut, step)
	}
	return rv, nil
}

// noteMarked says which steps of the run a revert undoes were marked done by hand: it doesn't undo them.
func (rv *revert) noteMarked(w io.Writer) {
	for _, s := range rv.marked {
		fmt.Fprintf(w, "note: step %s was marked done by hand in run %s, so its undo is not run\n", printable.Line(strconv.Quote(s)), short(rv.id))
	}
}

// half says whether the run may have changed something that a revert doesn't undo.
func (rv *revert) half() bool {
	return rv.lost || len(rv.failed)+len(rv.found)+len(rv.declined)+len(rv.cut) > 0
}

// noteHalf says which steps of the run a revert undoes may be half done: it doesn't undo them.
func (rv *revert) noteHalf(w io.Writer) {
	const check = "a revert doesn't undo it: check it by hand"
	name := func(step string) string { return printable.Line(strconv.Quote(step)) }
	if len(rv.failed) > 0 {
		fmt.Fprintf(w, "note: %s failed in that run and may have changed something; a revert doesn't undo a step that failed: check it by hand\n", strings.Join(rv.failed, ", "))
	}
	for _, s := range rv.found {
		fmt.Fprintf(w, "note: a resume found step %s done, which the run may have done itself; %s\n", name(s), check)
	}
	for _, s := range rv.declined {
		fmt.Fprintf(w, "note: step %s was answered no, and part of it may have been done; %s\n", name(s), check)
	}
	// As runs show says of a run with no end line, unless it is still going
	// or the lock can't tell.
	how, was := "the run stopped with no end recorded", "step %s was in progress when the run stopped, with no end recorded, and may have changed something"
	switch {
	case rv.unended && rv.lock == lockHeld:
		how = "the run is in progress"
		was = how + ", and step %s may have changed something"
	case rv.unended && rv.lock == lockUnknown:
		how = "the run has no recorded end"
		was = how + ", and step %s may have changed something"
	}
	for _, s := range rv.cut {
		fmt.Fprintf(w, "note: "+was+"; %s\n", name(s), check)
	}
	if rv.lost {
		last := ""
		if rv.last != "" {
			last = " (the last step it finished was " + name(rv.last) + ")"
		}
		fmt.Fprintf(w, "note: %s, and the steps this tool gives now aren't the ones the run had, so which step was in progress can't be told%s: check by hand what it may have changed\n", how, last)
	}
}

// notUndone lists the revert steps a run found to have no undo, from the
// events of the run.
func notUndone(events []engine.Event) []string {
	var steps []string
	for _, e := range events {
		if e.Event == "step" && e.Result == engine.NotUndone {
			steps = append(steps, strings.TrimPrefix(e.Step, engine.RevertPrefix))
		}
	}
	return steps
}

// undoFailedRun undoes what a run that failed had changed, when its action was
// started with --undo-on-failure: the steps that run changed, in reverse order,
// as a revert of it, which runs after the failed run ended and is a run of its
// own. It returns the failure, with what went wrong undoing it if something did;
// whole says that every step the run changed was undone.
func undoFailedRun(ctx context.Context, env *engine.Env, steps []engine.Step, id string, o engine.Options, failure error, hook func() *webhook) (whole bool, err error) {
	rv, err := revertOf(ctx, o.Dir, id, steps, o)
	if err != nil {
		return false, errors.Join(failure, fmt.Errorf("couldn't undo it: %w", err))
	}
	if len(rv.steps) == 0 {
		if rv.half() {
			fmt.Fprintf(env.Prompt, "run %s failed, with no finished step to undo\n", id)
			rv.noteHalf(env.Prompt)
		}
		return false, failure
	}
	fmt.Fprintf(env.Prompt, "run %s failed; undoing the steps it changed\n", id)
	rv.noteMarked(env.Prompt)
	rv.noteHalf(env.Prompt)
	o.Resume, o.AllowChanged, o.Reverts, o.MarkDone = false, false, id, ""
	o.Plan, o.NoChange, o.Started = nil, nil, nil
	before := env.NotUndone
	// The undo is a run like any other: the target's webhook hears of it.
	wh := hook()
	// The engine calls this once the undo's state is kept: only then is there one to resume.
	started := false
	o.Started = func() {
		started = true
		wh.start(ctx)
	}
	err = (&engine.Runner{Steps: rv.steps, Options: o}).Run(ctx, env)
	if errors.Is(err, context.Canceled) {
		err = lostErr(ctx, err) // lost while the engine took the run's own lock again
	}
	wh.end(ctx, withCode(runCode(ctx, err), err))
	if err != nil {
		next := "continue the undo with --revert " + id + " --resume"
		if !started {
			next = "it never began, so undo the run with --revert " + id
		}
		return false, errors.Join(failure, fmt.Errorf("undoing it failed: %w; %s", err, next))
	}
	if left := env.NotUndone - before; left > 0 {
		return false, errors.Join(failure, fmt.Errorf("%s it changed can't be undone: no undo is declared for them", plural(left, "step")))
	}
	return true, failure
}

// short is the start of a run's ID that runs shows.
func short(id string) string { return id[:min(8, len(id))] }

// undoneBy gives the run that undid the run with this ID, from the start lines
// of an audit log, or "" when none did.
func undoneBy(ctx context.Context, audit store.Audit, id string) string {
	by := ""
	audit.Read(ctx, func(line store.Line) bool {
		var l struct {
			RunID   string `json:"run_id"`
			Run     string `json:"run"`
			Reverts string `json:"reverts"`
		}
		if json.Unmarshal(line.Data, &l) == nil && l.Run == "start" && l.Reverts == id {
			by = l.RunID
			return false
		}
		return true
	})
	return by
}
