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
	"github.com/PMGCorp/zoidberg/internal/lockleft"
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
	// undoes is set when a step here has an undo to run.
	undoes bool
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
		return "", &unreadError{err}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no run %q", run)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%q is the start of %d runs' IDs; give more of it", run, len(ids))
}

// unreadError is a history that couldn't be read, which says nothing of what
// is in it.
type unreadError struct{ err error }

func (e *unreadError) Error() string { return "couldn't read the history: " + e.err.Error() }
func (e *unreadError) Unwrap() error { return e.err }

// revertOf finds what run changed in the action's audit log in dir and returns
// the steps that undo it, from the action's own steps. It returns nil steps
// when the run changed nothing. o has the version and target of the run.
func revertOf(ctx context.Context, dir store.Dir, run string, steps []engine.Step, o engine.Options) (*revert, error) {
	audit := dir.Audit()
	id, err := resolveRun(ctx, audit, run)
	if _, ok := errors.AsType[*unreadError](err); ok {
		return nil, err
	}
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
	if errors.Is(err, engine.ErrRunNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, &unreadError{err}
	}
	if changes.Reverts != "" {
		return nil, fmt.Errorf("run %s was itself a revert of run %s: to do it again, run the action", id, changes.Reverts)
	}
	if err := inTheWay(ctx, audit, id, changes, steps); err != nil {
		return nil, err
	}
	rv := &revert{id: id, steps: engine.Revert(steps, changes.Changed), marked: changes.MarkedDone, unfinished: changes.Result != "ok", unended: changes.Unended, lock: lock}
	rv.undoes = slices.ContainsFunc(changes.Changed, func(name string) bool {
		i := slices.IndexFunc(steps, func(s engine.Step) bool { return s.Name() == name })
		return i >= 0 && engine.UndoOf(steps[i]) != nil
	})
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

// inTheWay refuses a revert of run id when a later run's change is still there
// in a step the revert would undo: one with an undo. It names the newest such
// run, and, when that run can't be reverted yet either, the one to revert first.
func inTheWay(ctx context.Context, audit store.Audit, id string, changes *engine.RunChanges, steps []engine.Step) error {
	newest := func(c *engine.RunChanges) (engine.LaterRun, bool) {
		for _, l := range slices.Backward(c.Later) {
			l.Steps = slices.DeleteFunc(slices.Clone(l.Steps), func(name string) bool {
				i := slices.IndexFunc(steps, func(s engine.Step) bool { return s.Name() == name })
				return i < 0 || engine.UndoOf(steps[i]) == nil
			})
			if len(l.Steps) > 0 {
				return l, true
			}
		}
		return engine.LaterRun{}, false
	}
	later, ok := newest(changes)
	if !ok {
		return nil
	}
	// Each one found is after the one before, so this ends.
	first, of := later, ""
	for {
		c, err := engine.ChangesOf(ctx, audit, first.ID)
		if err != nil {
			return &unreadError{err}
		}
		next, ok := newest(c)
		if !ok {
			break
		}
		first, of = next, first.ID
	}
	what := fmt.Sprintf("run %s changed %s after run %s, so undoing run %s now would undo that change", short(later.ID), strings.Join(later.Steps, ", "), short(id), short(id))
	if of == "" {
		return fmt.Errorf("%s; revert run %s instead", what, short(later.ID))
	}
	return fmt.Errorf("%s; first revert run %s, which changed %s after run %s", what, short(first.ID), strings.Join(first.Steps, ", "), short(of))
}

// A revertDir is the Dir of a revert. What rv undoes was read before the lock
// was held, and since then the run may have gone on or ended, or another run
// may have changed the same things: Lock reads it again, and gives the lock only
// when nothing has changed.
type revertDir struct {
	store.Dir
	rv    *revert
	steps []engine.Step // the action's
	o     engine.Options
	// locked, when set, is called once the check has passed.
	locked func(context.Context)
	// replaced, when set, is called once the revert's own state has taken the
	// place of the one an earlier run left, which the revert can be stopped
	// before (see engine.Runner). It may be set by locked.
	replaced func()
	// look, when set, looks over the other logs again, and newer is the runs it
	// found before the lock.
	look  func(context.Context) (newerRuns, error)
	newer []string
	// signals, set for a revert that is a command of its own, is that
	// command's context: done when the run is stopped, not when it loses a
	// lock.
	signals context.Context
	// refused is why Lock gave no lock after taking it.
	refused error
}

// errRevertStale means the history of the run a revert undoes changed while the
// revert was starting.
var errRevertStale = errors.New("changed while this revert was starting, so nothing was undone")

func (d *revertDir) Lock(ctx context.Context) (store.Lease, error) {
	lease, err := d.Dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	// Read under d.signals: a lock lost meanwhile doesn't cut a read off, so a
	// store that has stopped answering is still heard to be the reason.
	read := ctx
	if d.signals != nil {
		read = d.signals
	}
	now, err := revertOf(read, d.Dir, d.rv.id, d.steps, d.o)
	if err == nil && now.history() != d.rv.history() {
		err = fmt.Errorf("the history of run %s %w", short(d.rv.id), errRevertStale)
	}
	if err == nil && d.look != nil {
		var found newerRuns
		if found, err = d.look(read); err == nil && !slices.Equal(found.ids(), d.newer) {
			err = fmt.Errorf("the newer changes to what run %s touched %w", short(d.rv.id), errRevertStale)
		}
	}
	// Not for an undo after a failure: its run has applied steps.
	silent := d.signals != nil && d.signals.Err() == nil && errors.Is(err, store.ErrNotAnswering)
	if silent {
		err = fmt.Errorf("%w; nothing was applied", err)
	}
	// A run stopped here ends as one stopped just before or after does: what
	// the read says then is of the stop, not of the history.
	if ctx.Err() != nil && !silent {
		return nil, lockleft.Add(ctx.Err(), lockleft.Note(lease.Close()))
	}
	if err != nil {
		note := lockleft.Note(lease.Close())
		// A lease that lapsed while the store was silent left its lock there.
		// One that Close let go is not lost, and nothing is left of it.
		if l, ok := lease.(interface{ Left() string }); ok && silent && note == "" {
			select {
			case <-lease.Lost():
				note = l.Left()
			default:
			}
		}
		err = lockleft.Add(err, note)
		d.refused = err
		return nil, err
	}
	if d.locked != nil {
		d.locked(ctx)
	}
	return &revertLease{Lease: lease, dir: d, earlier: savedRunID(d.Dir.LoadState(ctx))}, nil
}

// revertLease tells a revertDir when the state saved stops being the one of the
// earlier run.
type revertLease struct {
	store.Lease
	dir     *revertDir
	earlier string // the run the state held, "" when none could be read
	told    bool
}

func (l *revertLease) SaveState(ctx context.Context, data []byte) error {
	if err := l.Lease.SaveState(ctx, data); err != nil {
		return err
	}
	if !l.told && l.dir.replaced != nil && savedRunID(data, nil) != l.earlier {
		l.told = true
		l.dir.replaced()
	}
	return nil
}

// savedRunID is the run a state is of, as it was loaded or is saved; "" when
// that can't be told. Unlike stateRunID it names an abandoned run too.
func savedRunID(data []byte, err error) string {
	var st struct {
		RunID string `json:"run_id"`
	}
	if err != nil || json.Unmarshal(data, &st) != nil {
		return ""
	}
	return st.RunID
}

// savedProcess is the fingerprint of the run the state holds, "" when that can't
// be told.
func savedProcess(ctx context.Context, dir store.Dir) string {
	var st struct {
		Process string `json:"process"`
	}
	data, err := dir.LoadState(ctx)
	if err != nil || json.Unmarshal(data, &st) != nil {
		return ""
	}
	return st.Process
}

// history is what a revert read in the audit log, to compare two reads of it.
func (rv *revert) history() string {
	names := make([]string, len(rv.steps))
	for i, s := range rv.steps {
		names[i] = s.Name()
	}
	return fmt.Sprintf("%q %q %q %q %q %q %q %t %t %t", names, rv.failed, rv.found, rv.declined, rv.cut, rv.marked, rv.last, rv.lost, rv.unended, rv.unfinished)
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

// loggedNotUndone lists what notUndone does, from the audit log: a resumed
// revert doesn't come to a step again that it had already left.
func loggedNotUndone(ctx context.Context, audit store.Audit, revert string) ([]string, error) {
	var steps []string
	err := audit.Read(ctx, func(line store.Line) bool {
		var l auditLine
		if json.Unmarshal(line.Data, &l) == nil && l.RunID == revert && l.Result == string(engine.NotUndone) {
			if step := strings.TrimPrefix(l.Step, engine.RevertPrefix); !slices.Contains(steps, step) {
				steps = append(steps, step)
			}
		}
		return true
	})
	if err != nil {
		return nil, fmt.Errorf("%w, so whether it left a step not undone can't be told", &unreadError{err})
	}
	return steps, nil
}

// undoFailedRun undoes what a run that failed had changed, when its action was
// started with --undo-on-failure: the steps that run changed, in reverse order,
// as a revert of it, which runs after the failed run ended and is a run of its
// own. It returns the failure, with what went wrong undoing it if something did;
// whole says that every step the run changed was undone, and said that the
// error says already what to do about resuming the run.
// It doesn't start when look finds newer changes to what the run touched: a
// person has to be asked about those, and the --yes a run was given doesn't
// answer for them.
func undoFailedRun(ctx context.Context, env *engine.Env, steps []engine.Step, id string, o engine.Options, look func(context.Context) (newerRuns, error), failure error, code func(context.Context, error) int, hook func() *webhook, again func(resume bool) string) (whole, said bool, err error) {
	rv, err := revertOf(ctx, o.Dir, id, steps, o)
	if err != nil {
		return false, false, errors.Join(failure, fmt.Errorf("couldn't undo it: %w", err))
	}
	if len(rv.steps) == 0 {
		if rv.half() {
			fmt.Fprintf(env.Prompt, "run %s failed, with no finished step to undo\n", id)
			rv.noteHalf(env.Prompt)
		}
		return false, false, failure
	}
	if rv.undoes {
		found, err := look(ctx)
		if err != nil {
			return false, false, errors.Join(failure, fmt.Errorf("couldn't undo it: %w; nothing was undone", err))
		}
		for _, note := range found.notes {
			fmt.Fprintf(env.Prompt, "note: %s\n", note)
		}
		if len(found.runs) > 0 {
			fmt.Fprintln(env.Prompt, found.question(id))
			err := fmt.Errorf("nothing was undone: %s changed since what run %s touched; resume it or undo it anyway, not both, as once a revert changes something the run can't be resumed. To undo it anyway: %s", found.named(), short(id), again(false))
			// Where the undo of a run nobody watches would have been read: as
			// a gate that couldn't be asked, and on the webhook.
			if env.Events != nil {
				gate := found.gate(id)
				e := engine.Event{V: engine.EventVersion, RunID: id, Step: gate.StepName}
				ask, failed := e, e
				ask.Event, ask.Kind, ask.Text = "ask", "gate", gate.Summary
				failed.Event, failed.Result, failed.Error = "step", engine.Failed, err.Error()
				env.Events(ask)
				env.Events(failed)
			}
			hook().notStarted(ctx, err)
			return false, true, errors.Join(failure, err)
		}
	}
	fmt.Fprintf(env.Prompt, "run %s failed; undoing the steps it changed\n", id)
	rv.noteMarked(env.Prompt)
	rv.noteHalf(env.Prompt)
	o.Resume, o.AllowChanged, o.Reverts, o.MarkDone = false, false, id, ""
	o.Plan, o.NoChange, o.Started = nil, nil, nil
	dir := &revertDir{Dir: o.Dir, rv: rv, steps: steps, o: o}
	o.Dir = dir
	before := env.NotUndone
	// The undo is a run like any other: the target's webhook hears of it.
	wh := hook()
	o.Started = func() { wh.start(ctx) }
	// Only once the undo's own state is kept is there an undo to resume.
	kept := false
	dir.replaced = func() { kept = true }
	err = (&engine.Runner{Steps: rv.steps, Options: o}).Run(ctx, env)
	if errors.Is(err, context.Canceled) {
		err = lostErr(ctx, err) // lost while the engine took the run's own lock again
	}
	wh.end(ctx, withCode(code(ctx, err), err))
	if errors.Is(dir.refused, errRevertStale) {
		return false, false, errors.Join(failure, fmt.Errorf("couldn't undo it: %w; undo the run with %s", dir.refused, again(false)))
	}
	if dir.refused != nil {
		return false, false, errors.Join(failure, fmt.Errorf("couldn't undo it: %w", dir.refused))
	}
	if err != nil {
		// A manual undo that couldn't be kept says itself what to do.
		if se, ok := errors.AsType[*engine.StepError](err); ok && se.Phase == "record" {
			return false, true, errors.Join(failure, fmt.Errorf("undoing it failed: %w", err))
		}
		next := "continue the undo with " + again(true)
		if !kept {
			next = "it stopped before it changed anything, so resume the run, or undo it with " + again(false)
		}
		return false, true, errors.Join(failure, fmt.Errorf("undoing it failed: %w; %s", err, next))
	}
	if left := env.NotUndone - before; left > 0 {
		return false, false, errors.Join(failure, fmt.Errorf("%s it changed can't be undone: no undo is declared for them", plural(left, "step")))
	}
	return true, false, failure
}

// demands is what a target's rules ask of a command that is printed for a person
// to run, beyond the target and the values.
type demands struct {
	plan   bool // a run or a revert needs an approved plan
	reason bool // and --reason
}

func demandsOf(t *target, path []string, act Action) demands {
	return demands{
		plan:   t != nil && t.RequirePlan && !standardChange(t, path, act),
		reason: t != nil && t.RequireReason,
	}
}

// why is the --reason a printed command needs, for the person to fill in.
func (a demands) why() string {
	if a.reason {
		return " --reason WHY"
	}
	return ""
}

// undoCommand is what to type to undo run id, or with resume to go on with its
// undo. Where the target takes a revert only with an approved plan, that is a
// plan of a new revert, which leaves alone what is undone already.
func undoCommand(tool, id string, resume bool, a demands) string {
	switch {
	case a.plan:
		return fmt.Sprintf("--revert %s --plan FILE%s, have someone else approve it with %s plan approve FILE, then run %s apply FILE", id, a.why(), tool, tool)
	case resume:
		return "--revert " + id + " --resume" + a.why()
	}
	return "--revert " + id + a.why()
}

// short is the start of a run's ID that runs shows.
func short(id string) string { return id[:min(8, len(id))] }

// ranPlan says whether the run with this ID applied a plan, from its start
// line in an audit log.
func ranPlan(ctx context.Context, audit store.Audit, id string) bool {
	applied := false
	audit.Read(ctx, func(line store.Line) bool {
		var l struct {
			RunID string          `json:"run_id"`
			Run   string          `json:"run"`
			Plan  *engine.PlanRef `json:"plan"`
		}
		if json.Unmarshal(line.Data, &l) == nil && l.Run == "start" && l.RunID == id {
			applied = l.Plan != nil
			return false
		}
		return true
	})
	return applied
}

// revertsOf says, from an audit log, whether a revert of the run with this ID
// was started, and gives the first that undid something of it, or "".
func revertsOf(ctx context.Context, audit store.Audit, id string) (reverted bool, undid string) {
	reverts := map[string]bool{}
	audit.Read(ctx, func(line store.Line) bool {
		var l struct {
			RunID   string        `json:"run_id"`
			Run     string        `json:"run"`
			Reverts string        `json:"reverts"`
			Step    string        `json:"step"`
			Kind    string        `json:"kind"`
			Result  engine.Result `json:"result"`
		}
		switch {
		case json.Unmarshal(line.Data, &l) != nil:
		case l.Run == "start" && l.Reverts == id:
			reverts[l.RunID] = true
		case reverts[l.RunID] && l.Step != "" &&
			(l.Result == engine.Applied || l.Result == engine.MarkedDone || l.Result == engine.Confirmed && l.Kind == "manual"):
			undid = l.RunID
			return false
		}
		return true
	})
	return len(reverts) > 0, undid
}
