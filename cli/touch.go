package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/lockleft"
	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// A Touch names a thing that runs of an action change, such as a database.
// While a run holds it, no other run that touches it starts, of any action
// and any values: it is refused before its first step, with exit code 4. The
// run holds it as long as its process lasts. See Action.Touches.
//
//	cli.Touch{What: "database"}                      // the database of the target
//	cli.Touch{What: "role", Param: "name"}           // the role --name names, on the target
//	cli.Touch{What: "dns-zone", AllTargets: true}    // one thing, whatever the target
//
// A thing is told apart by its name, the value, and the target's name: two
// targets that are one server are two things, and runs without a target share
// theirs. Only runs that use the same state store see each other.
type Touch struct {
	// What is the thing's name: lower-case letters, digits and hyphens. The
	// same name in two actions is the same thing.
	What string
	// Param, when set, is the parameter whose value says which one: a
	// Required one, or one with a Default, and not SameRun. Values are
	// compared without case.
	Param string
	// AllTargets makes it one thing across every target, not one per target.
	AllTargets bool
}

// thingsDir is where the locks of touched things are in the store. No system
// can have the name, and a thing keeps no history, so runs never lists one.
const thingsDir = "_touch"

var touchName = regexp.MustCompile(`^[a-z0-9-]+$`)

// checkTouches panics on a Touch that can't work, as checkAction does for the
// rest of a registration.
func checkTouches(name string, act Action) {
	for _, t := range act.Touches {
		if !touchName.MatchString(t.What) {
			panic(fmt.Sprintf("cli: %s: Touch: %q is not a name for a thing: use lower-case letters, digits and hyphens", name, t.What))
		}
		if t.Param == "" {
			continue
		}
		i := slices.IndexFunc(act.Params, func(p Param) bool { return p.Name == t.Param })
		switch {
		case i < 0:
			panic(fmt.Sprintf("cli: %s: Touch %s: there is no parameter %s", name, t.What, t.Param))
		case act.Params[i].SameRun:
			panic(fmt.Sprintf("cli: %s: Touch %s: the parameter %s is SameRun, so it never changes what a run touches", name, t.What, t.Param))
		case !act.Params[i].Required && act.Params[i].Default == "":
			panic(fmt.Sprintf("cli: %s: Touch %s: the parameter %s may be empty: make it Required or give it a Default", name, t.What, t.Param))
		}
	}
}

// checkTouchShapes panics when two actions say different kinds of thing by
// one name, which would not keep each other out: one with a value and one
// without, or one per target and one for all targets.
func checkTouchShapes(all []checkItem) {
	type shape struct {
		value, allTargets bool
	}
	seen := map[string]shape{}
	by := map[string]string{}
	for _, it := range all {
		name := strings.Join(it.path, " ")
		for _, t := range it.act.Touches {
			s := shape{t.Param != "", t.AllTargets}
			if first, ok := seen[t.What]; ok && first != s {
				panic(fmt.Sprintf("cli: %s and %s declare the thing %q differently (one with a Param or AllTargets, one without), so they would not keep each other out: declare it the same way, or give one another name", by[t.What], name, t.What))
			}
			seen[t.What], by[t.What] = s, name
		}
	}
}

// oneForAllTargets is the name of a thing for all targets that a run of the
// action holds, or one of the actions it uses, or "".
func oneForAllTargets(name string, act Action) string {
	for _, t := range declaredTouches(name, act) {
		if t.AllTargets {
			return t.What
		}
	}
	return ""
}

// declaredTouches is what the action and the actions it uses declare.
func declaredTouches(name string, act Action) []Touch {
	touches := slices.Clone(act.Touches)
	used, _ := usedActions(name, act) // New has refused one that fails
	for _, u := range used {
		touches = append(touches, u.act.Touches...)
	}
	return touches
}

// thingHeld is the label of the first of the things that a run holds, or "".
func thingHeld(ctx context.Context, st store.Store, things []thing) string {
	for _, t := range things {
		if errors.Is(st.Dir(t.key).Held(ctx), store.ErrLocked) {
			return t.label
		}
	}
	return ""
}

// A thing is one thing a run touches: where its lock is, and what to call it.
type thing struct {
	key, label string
}

// thingValue is how a value takes part in a thing's key: a number however it
// is written, and text without case. Refusing a run that did not need it is
// safer than two runs on one thing. Flags arrive in one form already; a
// Default is as its author wrote it, which matters only for a number.
func thingValue(params []Param, name, value string) string {
	i := slices.IndexFunc(params, func(p Param) bool { return p.Name == name })
	if i >= 0 && params[i].Type == Int {
		if n, err := strconv.Atoi(value); err == nil {
			return strconv.Itoa(n)
		}
	}
	return strings.ToLower(value)
}

// thingKey is where the lock of what t names is, before the value: the thing of
// every value, or the one thing when t names no parameter.
func thingKey(tgt *target, t Touch) string {
	switch {
	case t.AllTargets:
		return thingsDir + "/all/" + t.What
	case tgt != nil:
		return thingsDir + "/target-" + tgt.name + "/" + t.What
	}
	return thingsDir + "/no-target/" + t.What
}

// thingOf is the thing that t, which a declares, is with these values; false
// when t names a parameter they give no value for.
func thingOf(tgt *target, a Action, t Touch, v map[string]string) (thing, bool) {
	key, label := thingKey(tgt, t), t.What
	if t.Param != "" {
		value := v[t.Param]
		if value == "" {
			return thing{}, false
		}
		sum := sha256.Sum256([]byte(thingValue(a.Params, t.Param, value)))
		key = path.Join(key, hex.EncodeToString(sum[:])[:16])
		label += " " + value
	}
	if !t.AllTargets && tgt != nil {
		label += " on " + tgt.name
	}
	return thing{key, printable.Line(label)}, true // a value is part of it
}

// thingsOf is what a run of the action touches: what it declares, and what
// every action whose steps it holds declares, at each level of use, each thing
// once, in the order they are locked.
func thingsOf(tgt *target, name string, act Action, values Values, steps []engine.Step) ([]thing, error) {
	used, err := usedActions(name, act)
	if err != nil {
		return nil, err
	}
	found := map[string]thing{}
	add := func(who string, a Action, v map[string]string) error {
		for _, t := range a.Touches {
			th, ok := thingOf(tgt, a, t, v)
			if !ok {
				return fmt.Errorf("%s locks the %s that --%s names, and it is empty", who, t.What, t.Param)
			}
			if _, ok := found[th.key]; !ok {
				found[th.key] = th
			}
		}
		return nil
	}
	if err := add(name, act, values); err != nil {
		return nil, err
	}
	for _, s := range steps {
		for _, u := range engine.ScopeUses(s) {
			i := slices.IndexFunc(used, func(x usedAction) bool { return x.path == u.Process })
			if i < 0 {
				continue // builtUses has refused it
			}
			if err := add(u.Process, used[i].act, u.Params); err != nil {
				return nil, err
			}
		}
	}
	return slices.SortedFunc(maps.Values(found), func(a, b thing) int { return cmp.Compare(a.key, b.key) }), nil
}

// A thingUse is one run on a thing: the one that holds it, or one that did not
// finish.
type thingUse struct {
	Action string            `json:"action"` // the command path
	Key    string            `json:"key"`    // of the action's own state: it names the action, target and values
	Target string            `json:"target,omitempty"`
	Params map[string]string `json:"params,omitempty"`
	By     string            `json:"by"`
	Since  time.Time         `json:"since"`
	RunID  string            `json:"run_id,omitempty"`
}

// describe is the action of a use, with its values: "db failover (name=a)".
func (u thingUse) describe() string {
	s := u.Action
	if len(u.Params) > 0 {
		s += " (" + Values(u.Params).String() + ")"
	}
	return s
}

func (u thingUse) who() string {
	return fmt.Sprintf("%s at %s", u.By, u.Since.Local().Format("2006-01-02 15:04"))
}

// A thingRecord is the state of a thing's lock.
type thingRecord struct {
	Holder     *thingUse  `json:"holder,omitzero"`
	Unfinished []thingUse `json:"unfinished,omitempty"` // oldest first
}

// maxUnfinished is how many runs that did not finish a thing remembers.
const maxUnfinished = 10

func readThing(ctx context.Context, dir store.Dir) (thingRecord, error) {
	var rec thingRecord
	data, err := dir.LoadState(ctx)
	if errors.Is(err, store.ErrNotExist) {
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return thingRecord{}, fmt.Errorf("the record in %s is unreadable: %w", dir, err)
	}
	return rec, nil
}

// stillThere says whether the state of a use's action still holds its run. A
// run that was cleaned away, abandoned or replaced has nothing to look at any
// more. When the state can't be read, the note stays.
func stillThere(ctx context.Context, st store.Store, u thingUse) bool {
	data, err := st.Dir(u.Key).LoadState(ctx)
	if errors.Is(err, store.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	var s struct {
		RunID     string `json:"run_id"`
		Abandoned bool   `json:"abandoned"`
	}
	return json.Unmarshal(data, &s) != nil || !s.Abandoned && s.RunID == u.RunID
}

// A heldThing is a thing this run holds.
type heldThing struct {
	thing
	lease    store.Lease
	rec      thingRecord
	recorded bool // the record says this run holds it
}

// A thingLocks are the things a run holds. me is this run.
type thingLocks struct {
	things []*heldThing
	me     thingUse
}

// halfDone says whether the step a run failed at may have done part of its
// work: its Apply or the check after it failed, its check is its apply, or it
// was tried again. An undo doesn't undo that step.
func halfDone(steps []engine.Step, events []engine.Event, err error) bool {
	if se, ok := errors.AsType[*engine.StepError](err); ok && (se.Phase == "apply" || se.Phase == "verify" || checkIsApply(steps, se.Step)) {
		return true
	}
	return slices.ContainsFunc(events, func(e engine.Event) bool { return e.Event == "step" && e.Result == engine.Retrying && !e.DryRun })
}

// runChanged says whether a run that failed may have changed something: its
// failed step may be half done, a step was applied, or a person confirmed a
// step done by hand. It goes by the run's own events, so it reads nothing from
// a store that may have stopped answering.
func runChanged(steps []engine.Step, events []engine.Event, err error) bool {
	byPerson := func(name string) bool {
		return slices.ContainsFunc(steps, func(s engine.Step) bool { return s.Name() == name && kindOf(s) == byHand })
	}
	return halfDone(steps, events, err) || slices.ContainsFunc(events, func(e engine.Event) bool {
		return e.Event == "step" && !e.DryRun && (e.Result == engine.Applied || e.Result == engine.Confirmed && byPerson(e.Step))
	})
}

// checkIsApply says the check of the step with this name is its change.
func checkIsApply(steps []engine.Step, name string) bool {
	return slices.ContainsFunc(steps, func(s engine.Step) bool {
		return s.Name() == name && slices.ContainsFunc(engine.LintOf(s), func(f engine.Finding) bool { return f.Rule == engine.RuleCheckIsApply })
	})
}

// thingBusy is the refusal because another run holds t.
func thingBusy(ctx context.Context, g *globals, dir store.Dir, t thing, cause error) error {
	msg := fmt.Sprintf("%s is held by another run", t.label)
	rec, err := readThing(ctx, dir)
	h := rec.Holder
	if err != nil || h == nil {
		return &usedLockedError{msg + ". Nothing was run; try again when it finishes.", cause}
	}
	msg += fmt.Sprintf(": %s, started by %s. Nothing was run; try again when it finishes.", h.describe(), h.who())
	if _, shared := dir.(store.Unlocker); shared {
		msg += "\nIf that run is gone, its lock ends by itself within 3 minutes, or: " + unlockCommand(g, *h)
	}
	return &usedLockedError{msg, cause}
}

// unlockCommand is the command that breaks the locks of a use.
func unlockCommand(g *globals, u thingUse) string {
	r := &runInfo{Action: u.Action, path: strings.Fields(u.Action), Target: u.Target, Params: u.Params}
	return commandFor(g, r, nil, "--unlock", "--reason") + " 'why'"
}

// lockThings takes every thing's lock, all or none, without waiting, and
// records that me holds them. A thing that is busy stops the run with
// ErrLocked. skip says which unfinished runs need no note, and watch is called
// with each lease.
func lockThings(ctx context.Context, st store.Store, g *globals, things []thing, me thingUse, skip func(thingUse) bool, watch func(store.Lease), notes io.Writer) (*thingLocks, error) {
	held := &thingLocks{me: me}
	fail := func(err error) (*thingLocks, error) {
		held.end(ctx, st, outcome{}, notes)
		return nil, err
	}
	for _, t := range things {
		dir := st.Dir(t.key)
		lease, err := dir.Lock(ctx)
		if errors.Is(err, store.ErrLocked) {
			return fail(thingBusy(ctx, g, dir, t, err))
		}
		if err != nil {
			return fail(fmt.Errorf("lock %s: %w", t.label, err))
		}
		held.things = append(held.things, &heldThing{thing: t, lease: lease})
		watch(lease)
	}
	for _, h := range held.things {
		rec, err := readThing(ctx, st.Dir(h.key))
		if err != nil {
			return fail(fmt.Errorf("lock %s: %w", h.label, err))
		}
		// A holder that is still recorded ended without saying so.
		// One whose run the state doesn't hold, a revert stopped at its questions,
		// takes nothing away from what was said of the run before it.
		if u := rec.Holder; u != nil && u.RunID != "" && stillThere(ctx, st, *u) {
			rec.Unfinished = append(slices.DeleteFunc(rec.Unfinished, func(x thingUse) bool { return x.Key == u.Key }), *u)
		}
		rec.Holder = nil
		rec.Unfinished = slices.DeleteFunc(rec.Unfinished, func(u thingUse) bool { return u.RunID == "" || !stillThere(ctx, st, u) })
		h.rec = rec
		if err := h.save(ctx, &me); err != nil {
			return fail(fmt.Errorf("lock %s: the record of who holds it couldn't be written: %w", h.label, err))
		}
		h.recorded = true
	}
	for _, h := range held.things {
		for _, u := range h.rec.Unfinished {
			if !skip(u) {
				fmt.Fprintf(notes, "note: %s\n", printable.Line(fmt.Sprintf("%s (by %s) touched %s and did not finish: see %s runs", u.describe(), u.who(), h.label, g.tool)))
			}
		}
	}
	return held, nil
}

// save writes the record with holder, or removes it when it says nothing.
func (h *heldThing) save(ctx context.Context, holder *thingUse) error {
	rec := h.rec
	rec.Holder = holder
	if rec.Holder == nil && len(rec.Unfinished) == 0 {
		if err := h.lease.RemoveState(ctx); err != nil {
			return err
		}
		h.lease.Tidy(ctx)
		return nil
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return h.lease.SaveState(ctx, data)
}

// started records the run's ID, once it has one, so that a run that is killed
// is known by it.
func (l *thingLocks) started(ctx context.Context, runID string, warn io.Writer) {
	l.me.RunID = runID
	for _, h := range l.things {
		if err := h.save(ctx, &l.me); err != nil {
			fmt.Fprintf(warn, "warning: %s\n", printable.Line(fmt.Sprintf("the record of who holds %s couldn't be written: %v", h.label, err)))
		}
	}
}

// outcome is how a run that held things ended. runID is the run its action's
// state holds now.
type outcome struct {
	ok, changed bool
	runID       string
}

// end records how the run ended and lets the things go. A run that changed
// something and did not end ok is remembered; one that ends ok takes away what
// was remembered of it. A record that can't be written is a warning: the run's
// own result stands.
func (l *thingLocks) end(ctx context.Context, st store.Store, o outcome, warn io.Writer) {
	// The run may be over because its context is: the records are still due.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for _, h := range slices.Backward(l.things) {
		if h.recorded {
			i := slices.IndexFunc(h.rec.Unfinished, func(u thingUse) bool { return u.Key == l.me.Key })
			mine := func(u thingUse) bool { return u.Key == l.me.Key }
			switch {
			case o.ok:
				h.rec.Unfinished = slices.DeleteFunc(h.rec.Unfinished, mine)
			case o.changed:
				me := l.me
				me.RunID = cmp.Or(o.runID, me.RunID)
				h.rec.Unfinished = append(slices.DeleteFunc(h.rec.Unfinished, mine), me)
				h.rec.Unfinished = h.rec.Unfinished[max(0, len(h.rec.Unfinished)-maxUnfinished):]
			case i >= 0 && o.runID != "":
				// A retry that changed nothing has taken the state: what the
				// earlier run changed is as it was.
				h.rec.Unfinished[i].RunID = o.runID
			}
			if err := h.save(ctx, nil); err != nil {
				fmt.Fprintf(warn, "warning: %s\n", printable.Line(fmt.Sprintf("the end of this run couldn't be recorded on %s: %v", h.label, err)))
			}
		}
		if !h.recorded {
			h.lease.Tidy(ctx) // a run refused for another thing leaves no folder
		}
		lockleft.Close(h.lease, warn)
	}
}
