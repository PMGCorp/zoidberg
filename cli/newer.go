package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/internal/standing"
	"github.com/PMGCorp/zoidberg/internal/stepkind"
	"github.com/PMGCorp/zoidberg/store"
)

// A revert's own log only has the runs with the same values. A run with other
// values, or of another action, may have changed the same thing since, and
// undoing the earlier run would take that away too. The things the actions
// declare with Touches are what ties the logs together.

// newerGate starts the name of the gate that asks about them; the short IDs of
// the runs follow, so that a resume that passed it asks again only about a run
// it didn't name.
const newerGate = "newer changes "

// listedRuns is how many runs the question names; it counts the rest.
const listedRuns = 3

// A newerRun is a run with other values, or of another action, whose change to
// a thing the reverted run touched is still there.
type newerRun struct {
	id, action, by string
	at             time.Time
	values         Values
	// shares are the things both touched, and unsure those the newer run may
	// have touched: its history has no value to tell them apart.
	shares, unsure []string
}

// newerRuns is what a look over the other logs found: the runs, newest first,
// and notes on histories that couldn't be matched to things.
type newerRuns struct {
	runs  []newerRun
	notes []string
}

// revertOrigin is the run a revert undoes, for the look.
type revertOrigin struct {
	tgt    *target
	key    string // the directory of its log
	run    string
	things []thing
}

// look finds the newer runs, reading only the logs of actions that declare a
// thing of the same kind, and of those only the ones written since the run's
// first change. A history that can't be read is an error.
func (o revertOrigin) look(ctx context.Context, g *globals, st store.Store) (newerRuns, error) {
	var found newerRuns
	if len(o.things) == 0 {
		return found, nil
	}
	own := standing.New()
	if err := st.Dir(o.key).Audit().Read(ctx, func(l store.Line) bool { own.Line(l.Data); return true }); err != nil {
		return found, &unreadError{err}
	}
	since := own.First(o.run)
	var unread error
	keys, err := st.Keys(ctx, func(err error) { unread = cmp.Or(unread, err) })
	if err == nil {
		err = unread
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return found, &unreadError{err}
	}
	for _, key := range keys {
		parts, target, ok := keyParts(key)
		if !ok || key == o.key {
			continue
		}
		name := strings.Join(parts, " ")
		it, known := findAction(g, name)
		if !o.couldShare(g, name, it.act, known, target) {
			continue
		}
		audit := st.Dir(key).Audit()
		if last := lastTime(ctx, audit); !last.IsZero() && !last.After(since) {
			continue
		}
		runs, err := readNewer(ctx, audit, since)
		if err != nil {
			return found, &unreadError{err}
		}
		if len(runs) > 0 && !known {
			found.notes = append(found.notes, fmt.Sprintf("the history of %s, an action this tool no longer has, wasn't looked at: what its newer runs changed can't be told", printable.Line(name)))
			continue
		}
		for _, r := range runs {
			shares, unsure, err := o.shared(name, it.act, target, r)
			if err != nil {
				return found, err
			}
			if len(shares)+len(unsure) > 0 {
				found.runs = append(found.runs, newerRun{id: r.id, action: name, by: r.by, at: r.at, values: r.values, shares: shares, unsure: unsure})
			}
		}
	}
	slices.SortFunc(found.runs, func(a, b newerRun) int { return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.id, b.id)) })
	slices.Sort(found.notes)
	found.notes = slices.Compact(found.notes)
	return found, nil
}

// couldShare says whether a log of this action and target could hold a run that
// touched one of o's things. An action the tool no longer has could, on the same
// target, or when one of the things is of every target.
func (o revertOrigin) couldShare(g *globals, name string, act Action, known bool, targetName string) bool {
	if !known {
		return o.tgt == nil && targetName == "" || o.tgt != nil && o.tgt.name == targetName ||
			slices.ContainsFunc(o.things, func(t thing) bool { return strings.HasPrefix(t.key, thingsDir+"/all/") })
	}
	return slices.ContainsFunc(declaredTouches(name, act), func(t Touch) bool { return o.has(thingKey(targetNamed(targetName), t)) })
}

// targetNamed is the target with this name, as far as a thing's key needs one.
func targetNamed(name string) *target {
	if name == "" {
		return nil
	}
	return &target{name: name}
}

// has says whether one of o's things is of the kind with this key.
func (o revertOrigin) has(kind string) bool {
	return slices.ContainsFunc(o.things, func(t thing) bool { return t.key == kind || strings.HasPrefix(t.key, kind+"/") })
}

// A loggedRun is what a log says of one run whose change is still there.
type loggedRun struct {
	id, by string
	at     time.Time
	values Values
	// uses are the values each used process was given, by its command path.
	uses []engine.ScopeUse
}

// readNewer gives the runs in audit with a change after since that no revert
// has undone.
func readNewer(ctx context.Context, audit store.Audit, since time.Time) ([]loggedRun, error) {
	t := standing.New()
	runs := map[string]*loggedRun{}
	err := audit.Read(ctx, func(l store.Line) bool {
		t.Line(l.Data)
		var line struct {
			auditLine
			ScopePath   string            `json:"scope_path"`
			ScopeParams map[string]string `json:"scope_params"`
		}
		if json.Unmarshal(l.Data, &line) != nil || line.RunID == "" {
			return true
		}
		r := runs[line.RunID]
		if r == nil {
			r = &loggedRun{id: line.RunID, by: line.User}
			runs[line.RunID] = r
		}
		if r.values == nil && line.Params != nil {
			r.values = line.Params
		}
		if line.ScopePath != "" && line.ScopeParams != nil {
			r.uses = append(r.uses, engine.ScopeUse{Process: line.ScopePath, Params: line.ScopeParams})
		}
		return true
	})
	if errors.Is(err, store.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []loggedRun
	for id, at := range t.Standing() {
		if r := runs[id]; r != nil && at.After(since) {
			r.at = at
			out = append(out, *r)
		}
	}
	return out, nil
}

// shared compares what a logged run of the action touched with o's things.
func (o revertOrigin) shared(name string, act Action, targetName string, r loggedRun) (shares, unsure []string, err error) {
	used, err := usedActions(name, act)
	if err != nil {
		return nil, nil, err
	}
	tgt := targetNamed(targetName)
	add := func(a Action, values map[string]string) {
		for _, t := range a.Touches {
			th, ok := thingOf(tgt, a, t, values)
			switch {
			case ok:
				if i := slices.IndexFunc(o.things, func(x thing) bool { return x.key == th.key }); i >= 0 && !slices.Contains(shares, th.label) {
					shares = append(shares, th.label)
				}
			case o.has(thingKey(tgt, t)) && !slices.Contains(unsure, t.What):
				unsure = append(unsure, t.What)
			}
		}
	}
	add(act, r.values)
	for _, u := range used {
		given := false
		for _, s := range r.uses {
			if s.Process == u.path {
				given = true
				add(u.act, s.Params)
			}
		}
		if !given {
			add(u.act, nil)
		}
	}
	return shares, unsure, nil
}

// question is the text of the gate that asks about n, before run id is undone.
func (n newerRuns) question(id string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Newer changes to what run %s touched are still there:\n", short(id))
	for _, r := range n.runs[:min(len(n.runs), listedRuns)] {
		shares := slices.Clone(r.shares)
		for _, what := range r.unsure {
			shares = append(shares, what+" (value unknown, so it may be the same one)")
		}
		by := ""
		if r.by != "" {
			by = " by " + r.by
		}
		fmt.Fprintf(&b, "  run %s, %s%s at %s", short(r.id), r.action, by, r.at.UTC().Format("2006-01-02 15:04 UTC"))
		if len(r.values) > 0 {
			fmt.Fprintf(&b, ", with %s", r.values.String())
		}
		fmt.Fprintf(&b, "; shares %s\n", strings.Join(shares, ", "))
	}
	if more := len(n.runs) - listedRuns; more > 0 {
		fmt.Fprintf(&b, "  and %d more\n", more)
	}
	fmt.Fprintf(&b, "Undoing run %s may take those changes away.", short(id))
	lines := strings.Split(b.String(), "\n")
	for i := range lines {
		lines[i] = printable.Line(lines[i]) // a value or a name is part of it
	}
	return strings.Join(lines, "\n")
}

// named says which runs n found, for an error: the first ones by ID.
func (n newerRuns) named() string {
	ids := n.ids()
	text := "run " + strings.Join(ids[:min(len(ids), listedRuns)], ", ")
	if len(ids) > 1 {
		text = "runs " + strings.Join(ids[:min(len(ids), listedRuns)], ", ")
	}
	if more := len(ids) - listedRuns; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// ids are the short IDs of the runs, newest first.
func (n newerRuns) ids() []string {
	ids := make([]string, len(n.runs))
	for i, r := range n.runs {
		ids[i] = short(r.id)
	}
	return ids
}

// gate is the step that asks about n before run id is undone. It stays out of
// the revert's fingerprint.
func (n newerRuns) gate(id string) *engine.Gate {
	gate := &engine.Gate{StepName: newerGate + strings.Join(n.ids(), "+"), Summary: n.question(id)}
	stepkind.Aside(gate)
	return gate
}

// coveredBy says whether gates, by name, asked about every run in n.
func (n newerRuns) coveredBy(gates []string) bool {
	return !slices.ContainsFunc(n.ids(), func(id string) bool {
		return !slices.ContainsFunc(gates, func(name string) bool {
			ids, ok := strings.CutPrefix(name, newerGate)
			return ok && slices.Contains(strings.Split(ids, "+"), id)
		})
	})
}

// passedSteps are the steps that the revert of run id whose state dir holds has
// completed.
func passedSteps(ctx context.Context, dir store.Dir, id string) []string {
	data, err := dir.LoadState(ctx)
	if err != nil {
		return nil
	}
	var st struct {
		Reverts   string   `json:"reverts"`
		Completed []string `json:"completed"`
	}
	if json.Unmarshal(data, &st) != nil || st.Reverts != id {
		return nil
	}
	return st.Completed
}
