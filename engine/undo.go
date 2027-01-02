package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/internal/standing"
	"github.com/PMGCorp/zoidberg/internal/stepkind"
	"github.com/PMGCorp/zoidberg/store"
)

// Undo returns s with the step that undoes it. The undo is an ordinary step:
// its Check says whether the change is already undone, and its Apply undoes
// it, so undoing can be repeated, shows in a dry run, and can be any executor's
// step or a Manual instruction. Undo on a step that already has one replaces
// it, and keeps its limits and purpose.
//
// A step's undo is for the change the step's Apply makes. Its Check must say
// "undone" when the step never ran, such as "the role is absent", so that
// undoing a step that changed nothing changes nothing: a revert undoes only
// the steps a run changed, but the undo's Check is what makes it safe to
// repeat. Give a Manual step its undo in its Undo field instead: a step a
// person does is one the Runner must see as it is, so Undo panics for a Manual
// step or a Gate.
func Undo(s, undo Step) Step {
	if undo == nil {
		panic(fmt.Sprintf("engine: step %q: no undo given", s.Name()))
	}
	w := wrap(s, "an undo")
	w.undo = undo
	return w
}

// UndoOf returns the step that undoes s, or nil when s has none: one Undo gave
// it, or a Manual step's Undo field.
func UndoOf(s Step) Step {
	switch s := s.(type) {
	case *wrapped:
		return s.undo
	case *Manual:
		return s.Undo
	}
	return nil
}

func init() {
	stepkind.Aside = func(v any) { v.(*Gate).aside = true }
	standing.New = func() standing.Tracker {
		return &tracker{standing: map[string]map[string]time.Time{}, reverts: map[string]string{}, first: map[string]time.Time{}}
	}
	stepkind.Leaves = func(v any) bool {
		s := v.(Step)
		if q, ok := s.(question); ok {
			if _, gate := q.question(); gate {
				return false
			}
		}
		return UndoOf(s) == nil && waiterOf(s) == nil && LimitsOf(s).Poll == 0
	}
}

// hasUndo reports whether any of the steps declares an undo: the engine says
// which have none only then, since an action without any never offered undoing.
func hasUndo(steps []Step) bool {
	return slices.ContainsFunc(steps, func(s Step) bool { return UndoOf(s) != nil })
}

// RevertPrefix starts the name of each step of a revert: the step that undoes
// "write-page" is "undo write-page".
const RevertPrefix = "undo "

// A notUndone is the place in a revert of a step that it can't undo, and why.
type notUndone struct{ name, why string }

func (n notUndone) Name() string                                   { return n.name }
func (n notUndone) Check(context.Context, *Env) (bool, error)      { return true, nil }
func (n notUndone) Apply(context.Context, *Env) error              { return nil }
func (n notUndone) notUndone() string                              { return n.why }
func (n notUndone) Describe(context.Context, *Env) (string, error) { return "", nil }

type notUndoneStep interface{ notUndone() string }

// named is a step under another name.
type named struct {
	Step
	name  string
	scope *scopeInfo
}

func (n named) Name() string { return n.name }

// Lint forwards to the step it names, so that a revert's undo and a composed
// action's step keep what the step's own type says of it (a step with no check).
func (n named) Lint() []Finding { return LintOf(n.Step) }

func (n named) Describe(ctx context.Context, env *Env) (string, error) {
	if d, ok := n.Step.(Describer); ok {
		return d.Describe(ctx, env)
	}
	return "", nil
}

func (n named) Doc() string {
	if d, ok := n.Step.(Documented); ok {
		return d.Doc()
	}
	return ""
}

// rename returns s under name, as a step the Runner still sees for what it is:
// a Manual step or a Gate keeps asking, and limits stay.
func rename(s Step, name string) Step {
	switch s := s.(type) {
	case *Manual:
		c := *s
		c.StepName = name
		return &c
	case *Gate:
		c := *s
		c.StepName = name
		return &c
	case *wrapped:
		c := *s
		c.Step = rename(s.Step, name)
		return &c
	}
	return named{Step: s, name: name}
}

// Revert returns the steps that undo what a run changed: for each name in
// changed, last first, the step Undo declared for the step of that name,
// named "undo <name>". changed is the order the run changed the steps in, which
// ChangesOf gives, so a revert undoes them in the reverse of what the run did
// even when the process has been reordered since. A step with no undo, or one
// the process no longer has, is there as a place that the run reports as not
// undone (Env.NotUndone counts them), so a revert goes on with the steps it
// can undo.
func Revert(steps []Step, changed []string) []Step {
	byName := make(map[string]Step, len(steps))
	for _, s := range steps {
		byName[s.Name()] = s
	}
	var undo []Step
	for _, name := range slices.Backward(changed) {
		s, ok := byName[name]
		if u := UndoOf(s); u != nil {
			r := rename(u, RevertPrefix+name)
			if sc := scopeOf(byName[name]); sc != nil {
				r = withScope(r, sc) // the undo is written in the terms of its process
			}
			undo = append(undo, r)
		} else {
			why := "has no undo"
			if !ok {
				why = stepkind.Gone
			}
			undo = append(undo, notUndone{RevertPrefix + name, why})
		}
	}
	return undo
}

// ErrRunNotFound means the audit log has no run with that ID.
var ErrRunNotFound = errors.New("no such run")

// RunChanges is what the audit log says a run did.
type RunChanges struct {
	// Changed are the names of the steps the run changed, in the order it
	// did: the steps whose Apply ran and succeeded, and the Manual steps a
	// person did and confirmed. A step the run found already done isn't here,
	// and neither is one that failed, since a failed Apply may have changed
	// nothing or part of something: the engine can't tell.
	Changed []string
	// Failed are the steps that failed and may have changed something: not
	// those the log says no Apply was called for.
	Failed []string
	// MarkedDone are the steps an operator marked done by hand. The run didn't
	// change them, so a revert has nothing to undo there.
	MarkedDone []string
	// Reverts is the run this run reverts, when it was a revert.
	Reverts string
	// Result is how the run's last invocation ended: "ok", "failed", or ""
	// when it has no end line, as a run that was killed.
	Result string
	// Later are the runs after this one that changed a step this run changed,
	// and whose change to it no revert has undone since: what is there is
	// theirs, so undoing this run's step would take it away. A revert of this
	// run doesn't count, nor does a run that only found the step done.
	Later []LaterRun
	// Cut has, for each invocation that stopped with no end line, unless it
	// had stopped at a failed or refused step, the steps the log showed
	// completed by then, in the order they first did. A step may have been
	// applying then: InProgress says which.
	Cut [][]string
	// Unended is set when the last invocation has no end line: it was killed,
	// or it is still going.
	Unended bool
	// Skipped are the steps a line says were found already done. Declined are
	// the Manual steps a person answered no to, and that no line since says
	// were done.
	Skipped, Declined []string
	// Process is the fingerprint of the steps the run had, or "" when the log
	// gives none or more than one.
	Process string

	// What note has seen: an invocation with no end line yet, the steps
	// completed so far, whether the invocation stopped at a step, and whether
	// the log gives more than one fingerprint.
	open           bool
	done           []string
	stopped, mixed bool
}

// InProgress gives the steps that may have been applying when an invocation of
// the run stopped with no end line: for each, the first of steps, the run's own
// list in order, that no line had shown completed. A gate, a wait and a polling
// step call no Apply, so none of them is given, except a polling step whose
// check is its change (RuleCheckIsApply).
func (c *RunChanges) InProgress(steps []Step) []string {
	var names []string
	for _, done := range c.Cut {
		i := slices.IndexFunc(steps, func(s Step) bool { return !slices.Contains(done, s.Name()) })
		if i < 0 {
			continue
		}
		s := steps[i]
		if _, gate := s.(*Gate); gate || waiterOf(s) != nil || LimitsOf(s).Poll > 0 && !checkIsApply(s) {
			continue
		}
		if !slices.Contains(names, s.Name()) {
			names = append(names, s.Name())
		}
	}
	return names
}

// A LaterRun is a run after another that changed some of the steps the other
// changed.
type LaterRun struct {
	ID    string
	Steps []string
}

// ChangesOf reads the audit log for the run with this ID, with every
// invocation of it, resumes included. It returns ErrRunNotFound when the log
// holds no line of that run.
func ChangesOf(ctx context.Context, audit store.Audit, runID string) (*RunChanges, error) {
	res := &RunChanges{}
	found := false
	// Every run's changes, and the order the runs first appear in: a run's
	// lines are together in the log, since it holds the lock.
	var order []string
	changes := map[string]*RunChanges{}
	// The steps each run changed that are still as it left them.
	stands := map[string]map[string]time.Time{}
	err := audit.Read(ctx, func(l store.Line) bool {
		var rec auditRecord
		if json.Unmarshal(l.Data, &rec) == nil && rec.RunID != "" {
			c, ok := changes[rec.RunID]
			if !ok {
				c = &RunChanges{}
				changes[rec.RunID] = c
				order = append(order, rec.RunID)
			}
			c.note(rec)
			stand(stands, c.Reverts, rec)
			if rec.RunID == runID {
				found = true
				res.note(rec)
			}
		}
		return true
	})
	if errors.Is(err, store.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	res.Unended = res.open
	if res.open {
		res.cut()
	}
	later := false
	for _, id := range order {
		if id == runID {
			later = true
			continue
		}
		if !later {
			continue
		}
		var same []string
		for _, s := range changes[id].Changed {
			if _, ok := stands[id][s]; ok && slices.Contains(res.Changed, s) {
				same = append(same, s)
			}
		}
		if len(same) > 0 {
			res.Later = append(res.Later, LaterRun{ID: id, Steps: same})
		}
	}
	return res, nil
}

// madeChange reports whether the line says its step's change was made: by the
// step's Apply, or by a person who did a manual step, whoever confirmed it.
func madeChange(rec auditRecord) bool {
	return rec.Step != "" && (rec.Result == Applied || rec.Result == Confirmed && rec.Kind == "manual")
}

// stand keeps, line by line, which changes are still there. A run's change to a
// step stands from the line that says it was made until a revert of that run
// says its undo was done or found done. reverts is the run the line's own run
// reverts, or "". An undo that failed, or was answered no, undid nothing.
func stand(standing map[string]map[string]time.Time, reverts string, rec auditRecord) {
	if reverts == "" {
		if madeChange(rec) {
			if standing[rec.RunID] == nil {
				standing[rec.RunID] = map[string]time.Time{}
			}
			standing[rec.RunID][rec.Step] = rec.Time
		}
		return
	}
	// Another person's answer to a manual undo frees nothing: the revert's own
	// line does, once it goes on.
	step, undo := strings.CutPrefix(rec.Step, RevertPrefix)
	if !undo || rec.Via != "" {
		return
	}
	switch rec.Result {
	case Applied, Skipped, Waited, MarkedDone:
		delete(standing[reverts], step)
	case Confirmed:
		if rec.Kind == "manual" {
			delete(standing[reverts], step)
		}
	}
}

// A tracker is the [standing.Tracker]: stand, one line at a time.
type tracker struct {
	standing map[string]map[string]time.Time
	reverts  map[string]string // the run each revert reverts
	first    map[string]time.Time
}

func (t *tracker) Line(data []byte) {
	var rec auditRecord
	if json.Unmarshal(data, &rec) != nil || rec.RunID == "" {
		return
	}
	if rec.Run == "start" && rec.Reverts != "" {
		t.reverts[rec.RunID] = rec.Reverts
	}
	if t.reverts[rec.RunID] == "" && madeChange(rec) && t.first[rec.RunID].IsZero() {
		t.first[rec.RunID] = rec.Time
	}
	stand(t.standing, t.reverts[rec.RunID], rec)
}

func (t *tracker) First(run string) time.Time { return t.first[run] }

func (t *tracker) Standing() map[string]time.Time {
	out := map[string]time.Time{}
	for run, steps := range t.standing {
		for _, at := range steps {
			if at.After(out[run]) {
				out[run] = at
			}
		}
	}
	return out
}

// cut records what was completed when an invocation stopped with no end line.
func (c *RunChanges) cut() {
	if !c.stopped {
		c.Cut = append(c.Cut, slices.Clone(c.done))
	}
}

// follow keeps, line by line, what a revert needs to name the steps that may be
// half done. It goes before note, which changes what an open invocation means.
func (c *RunChanges) follow(rec auditRecord) {
	switch {
	case rec.Process == "" || c.mixed:
	case c.Process == "":
		c.Process = rec.Process
	case c.Process != rec.Process:
		c.Process, c.mixed = "", true
	}
	if rec.Run == "start" {
		if c.open {
			c.cut()
		}
		c.stopped = false
		return
	}
	// Not another person's answer, nor a line about a credential.
	if rec.Step == "" || rec.Via != "" || rec.Lease != "" {
		return
	}
	switch rec.Result {
	case Applied, Confirmed, Waited, Resumed, Skipped, MarkedDone:
		c.stopped = false
		if !slices.Contains(c.done, rec.Step) {
			c.done = append(c.done, rec.Step)
		}
		if rec.Result == Skipped && !slices.Contains(c.Skipped, rec.Step) {
			c.Skipped = append(c.Skipped, rec.Step)
		}
		if rec.Result != Skipped && rec.Result != Resumed {
			c.Declined = slices.DeleteFunc(c.Declined, func(s string) bool { return s == rec.Step })
		}
	case Failed:
		c.stopped = true
	case Refused:
		c.stopped = true
		if rec.Kind == "manual" && !slices.Contains(c.Declined, rec.Step) {
			c.Declined = append(c.Declined, rec.Step)
		}
	}
}

func (c *RunChanges) note(rec auditRecord) {
	c.follow(rec)
	switch {
	case rec.Run == "start" && rec.Reverts != "":
		c.open = true
		c.Reverts = rec.Reverts
		c.Result = ""
	case rec.Run == "start":
		c.open = true
		c.Result = ""
	case rec.Run == "end":
		c.open = false
		c.Result = string(rec.Result)
	case rec.Step == "":
	case madeChange(rec):
		if !slices.Contains(c.Changed, rec.Step) {
			c.Changed = append(c.Changed, rec.Step)
		}
		c.Failed = slices.DeleteFunc(c.Failed, func(s string) bool { return s == rec.Step })
	case rec.Result == MarkedDone:
		if !slices.Contains(c.MarkedDone, rec.Step) {
			c.MarkedDone = append(c.MarkedDone, rec.Step)
		}
		c.Failed = slices.DeleteFunc(c.Failed, func(s string) bool { return s == rec.Step })
	case rec.Result == Failed && !rec.NotApplied:
		if !slices.Contains(c.Failed, rec.Step) && !slices.Contains(c.Changed, rec.Step) {
			c.Failed = append(c.Failed, rec.Step)
		}
	}
}

// A RevertMismatchError is the error of a resume that isn't of the run's own
// kind: a revert resumed as a run, or a run as a revert, or one revert as
// another.
type RevertMismatchError struct{ Started, Now string }

func (e *RevertMismatchError) Error() string {
	switch {
	case e.Started == "":
		return "the last run isn't a revert, so it can't be continued as one"
	case e.Now == "":
		return "the last run was a revert of run " + e.Started + ", so it is continued with --revert " + e.Started + " --resume"
	}
	return "the last run was a revert of run " + e.Started + ", not of run " + e.Now
}
