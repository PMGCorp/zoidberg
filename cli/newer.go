package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// newerGate starts the name of the gate that asks about them, so that a resume
// that passed it asks again only about a run it didn't cover: see gateName.
const newerGate = "newer changes "

// listedRuns is how many runs the question names; it counts the rest.
const listedRuns = 3

// clockSlack is how far behind the clock of a log's newest run may be, when an
// older run in it changed something after the reverted run did.
const clockSlack = 24 * time.Hour

// lookReaders is how many logs a look reads at a time: on a shared store each
// is several requests.
const lookReaders = 8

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
	var others []*otherLog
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
		others = append(others, &otherLog{name: name, target: target, act: it.act, known: known, audit: st.Dir(key).Audit()})
	}
	readOthers(ctx, others, since)
	if err := ctx.Err(); err != nil {
		return found, &unreadError{err}
	}
	// In the order of the keys, so that what is found, and which error is
	// given, don't depend on which read ended first.
	for _, l := range others {
		if l.err != nil {
			return found, &unreadError{l.err}
		}
		if len(l.runs) > 0 && !l.known {
			found.notes = append(found.notes, fmt.Sprintf("the history of %s, an action this tool no longer has, wasn't looked at: what its newer runs changed can't be told", printable.Line(l.name)))
			continue
		}
		for _, r := range l.runs {
			shares, unsure, err := o.shared(l.name, l.act, l.target, r)
			if err != nil {
				return found, err
			}
			if len(shares)+len(unsure) > 0 {
				found.runs = append(found.runs, newerRun{id: r.id, action: l.name, by: r.by, at: r.at, values: r.values, shares: shares, unsure: unsure})
			}
		}
	}
	slices.SortFunc(found.runs, func(a, b newerRun) int { return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.id, b.id)) })
	slices.Sort(found.notes)
	found.notes = slices.Compact(found.notes)
	return found, nil
}

// An otherLog is a log that could hold a newer run, and what reading it gave.
type otherLog struct {
	name, target string
	act          Action
	known        bool
	audit        store.Audit
	runs         []loggedRun
	err          error
}

// readOthers reads the logs, several at a time. After one that can't be read,
// or a cancel, no more are started; those already started are waited for, so
// that the first failure in the list's order is always among them.
func readOthers(ctx context.Context, logs []*otherLog, since time.Time) {
	var wg sync.WaitGroup
	var failed atomic.Bool
	slots := make(chan struct{}, lookReaders)
	for _, l := range logs {
		slots <- struct{}{}
		if failed.Load() || ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			last, err := lastTime(ctx, l.audit)
			switch {
			case errors.Is(err, store.ErrNotAnswering):
				l.err = err // another read would only wait again
			case err == nil && !last.IsZero() && !last.After(since.Add(-clockSlack)):
				return // nothing in it is newer
			default: // after another error too: last may not be the newest
				l.runs, l.err = readNewer(ctx, l.audit, since)
			}
			if l.err != nil {
				failed.Store(true)
			}
		})
	}
	wg.Wait()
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
	// ran holds the command path of each used process a line is of.
	ran map[string]bool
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
			r = &loggedRun{id: line.RunID, by: line.User, ran: map[string]bool{}}
			runs[line.RunID] = r
		}
		if r.values == nil && line.Params != nil {
			r.values = line.Params
		}
		if line.ScopePath != "" {
			r.ran[line.ScopePath] = true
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
	named := map[string]bool{} // what kinds of thing are shared for certain
	add := func(a Action, values map[string]string) {
		for _, t := range a.Touches {
			th, ok := thingOf(tgt, a, t, values)
			switch {
			case ok:
				if slices.ContainsFunc(o.things, func(x thing) bool { return x.key == th.key }) {
					named[t.What] = true
					if !slices.Contains(shares, th.label) {
						shares = append(shares, th.label)
					}
				}
			case o.has(thingKey(tgt, t)) && !slices.Contains(unsure, t.What):
				unsure = append(unsure, t.What)
			}
		}
	}
	add(act, r.values)
	// A line under a path the action no longer uses: a use was renamed or
	// dropped since, so which of today's ran can't be told.
	moved := false
	for path := range r.ran {
		moved = moved || !slices.ContainsFunc(used, func(u usedAction) bool { return u.path == path })
	}
	for _, u := range used {
		given := false
		for _, s := range r.uses {
			if s.Process == u.path {
				given = true
				add(u.act, s.Params)
			}
		}
		if given {
			continue
		}
		// No values logged: it ran without any, or only what it uses did (a
		// line names the innermost use), or it didn't run.
		inner, err := usedActions(u.path, u.act)
		if err != nil {
			return nil, nil, err
		}
		if moved || r.ran[u.path] || slices.ContainsFunc(inner, func(x usedAction) bool { return r.ran[x.path] }) {
			add(u.act, nil)
		}
	}
	unsure = slices.DeleteFunc(unsure, func(what string) bool { return named[what] })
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
	gate := &engine.Gate{StepName: n.gateName(), Summary: n.question(id)}
	stepkind.Aside(gate)
	return gate
}

// gateName is short however many runs there are: their short IDs, or, for more
// than are listed, two of them, how many more, and a sum of the whole set.
func (n newerRuns) gateName() string {
	ids := n.ids()
	if len(ids) <= listedRuns {
		return newerGate + strings.Join(ids, "+")
	}
	full := make([]string, len(n.runs))
	for i, r := range n.runs {
		full[i] = r.id
	}
	slices.Sort(full)
	sum := sha256.Sum256([]byte(strings.Join(full, " ")))
	return fmt.Sprintf("%s%s+%s+%d more %x", newerGate, ids[0], ids[1], len(ids)-2, sum[:6])
}

// unnamed are the runs in n that none of gates, by name, lists: all of n when a
// gate only counted some of its runs, since which those were can't be told.
func (n newerRuns) unnamed(gates []string) newerRuns {
	named := map[string]bool{}
	for _, name := range gates {
		if list, ok := strings.CutPrefix(name, newerGate); ok {
			for id := range strings.SplitSeq(list, "+") {
				if strings.Contains(id, " more ") {
					return n
				}
				named[id] = true
			}
		}
	}
	n.runs = slices.DeleteFunc(slices.Clone(n.runs), func(r newerRun) bool { return named[short(r.id)] })
	return n
}

// coveredBy says whether gates, by name, asked about every run in n. A name
// covers the runs whose IDs it lists, and one that counts the rest covers those
// only as the very set it was made of.
func (n newerRuns) coveredBy(gates []string) bool {
	if slices.Contains(gates, n.gateName()) {
		return true
	}
	var asked []string
	for _, name := range gates {
		if list, ok := strings.CutPrefix(name, newerGate); ok {
			asked = append(asked, strings.Split(list, "+")...)
		}
	}
	return !slices.ContainsFunc(n.ids(), func(id string) bool { return !slices.Contains(asked, id) })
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
