package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"

	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/internal/readback"
)

// fleetPause waits d, or until ctx ends. A test replaces it.
var fleetPause = func(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

const (
	// fleetWake is the longest one pause of a canary wait lasts: the wait ends by
	// the wall clock, so a machine that slept through it doesn't wait it again.
	fleetWake = 30 * time.Second
	// A canary whose checks couldn't be read is looked at this many times in all,
	// this far apart: a dry run tries a check once, and one failed read
	// shouldn't stop a fleet that nobody watches.
	fleetLooks      = 3
	fleetLooksApart = 5 * time.Second
)

// fleetWaitEvent is the line --output json writes when a fleet starts to wait
// after its canary. Until is left out in a dry run, which doesn't wait.
type fleetWaitEvent struct {
	V       int       `json:"v"`
	Event   string    `json:"event"`
	FleetID string    `json:"fleet_id"`
	Seconds float64   `json:"seconds"`
	Until   time.Time `json:"until,omitzero"`
	Canary  []string  `json:"canary"`
	Waiting int       `json:"waiting"`
}

// canaryWait is the pause between a fleet's canary and the rest, and the second
// look at the canary's checks that ends it.
type canaryWait struct {
	g    *globals
	path []string
	act  Action
	o    *runOpts
	d    time.Duration
}

// until is when the wait ends: d from now, or, when no canary ran in this
// command (ran is zero), d from when the last of their runs ended (succeeded), and
// never more than d from now, since that end may be by another machine's clock.
func (w canaryWait) until(ran bool, succeeded time.Time) time.Time {
	end := now().Add(w.d)
	if !ran && !succeeded.IsZero() && succeeded.Add(w.d).Before(end) {
		end = succeeded.Add(w.d)
	}
	return end.UTC().Round(0) // without the monotonic reading, which stops while a machine sleeps
}

// sleep waits until the time until, or until ctx ends.
func (w canaryWait) sleep(ctx context.Context, until time.Time) {
	for left := until.Sub(now()); left > 0 && ctx.Err() == nil; left = until.Sub(now()) {
		fleetPause(ctx, min(left, fleetWake))
	}
}

// look reads a canary's checks again. notDone says which step is no longer
// done; unread, why they couldn't all be read, after as many tries as
// fleetLooks. Both are empty when no check says not done, and when ctx ended,
// which the caller reads first. read says a check answered done.
func (w canaryWait) look(ctx context.Context, tgt *target) (notDone, unread string, read bool) {
	for try := 1; ctx.Err() == nil; try++ {
		notDone, unread, read = w.lookOnce(ctx, tgt)
		if ctx.Err() != nil {
			break
		}
		if notDone != "" || unread == "" || try == fleetLooks {
			return notDone, unread, read
		}
		fleetPause(ctx, fleetLooksApart)
	}
	return "", "", false
}

// lookOnce is check's look at the action on tgt, with the fleet's values: it asks
// nothing, writes no history and sends nothing.
func (w canaryWait) lookOnce(ctx context.Context, tgt *target) (notDone, unread string, read bool) {
	st, err := w.g.openStore(ctx)
	if err != nil {
		return "", err.Error(), false
	}
	name := strings.Join(w.path, " ")
	// Said here to name the lock.
	if _, run, err := actionValues(name, w.act.Params, tgt, w.o.flagValues); err == nil {
		if err := st.Dir(actionKey(w.path, tgt, run)).Held(ctx); errors.Is(err, store.ErrLocked) {
			return "", fmt.Sprintf("a run of %s on target %s holds its lock", name, tgt.name), false
		}
	}
	var skip []string
	ctx = readback.With(ctx, func(step string) { skip = append(skip, step) })
	res := checkOne(ctx, w.g, st, tgt, checkItem{w.path, w.act}, w.o.flagValues)
	for _, s := range res.Steps {
		if slices.Contains(skip, s.Step) {
			continue
		}
		// Only these go on: done, a check that can't know yet, and a failed
		// check, which is read below. Any other result is not done.
		switch s.Result {
		case engine.WouldSkip:
			read = true
			continue
		case engine.Unknown, engine.Failed:
			continue
		}
		text := s.Step
		if s.Expected != "" {
			text += ": expected " + s.Expected
		}
		if s.Found != "" {
			text += ", found " + s.Found
		}
		return printable.Line(text), "", read
	}
	if res.Status == checkCouldNot || res.Status == checkNotChecked {
		first, _, _ := strings.Cut(res.Error, "\n")
		return "", printable.Line(first), read
	}
	return "", "", read
}

// canaryNames is "canary web-1" or "canaries web-1, web-2".
func canaryNames(names []string) string {
	if len(names) == 1 {
		return "canary " + names[0]
	}
	return "canaries " + strings.Join(names, ", ")
}

// say writes the start of the wait: a line for a person and, with --output
// json, the event.
func (w canaryWait) say(stdout, stderr io.Writer, id string, canary []string, waiting int, until time.Time) {
	if w.o.dryRun {
		fmt.Fprintf(stderr, "a run would wait %s here and read the checks of %s again, before the other %s\n",
			shortSpan(w.d), canaryNames(canary), plural(waiting, "target"))
	} else if left := until.Sub(now()); left > 0 {
		fmt.Fprintf(stderr, "%s succeeded: waiting %s, until %s, before the other %s\n",
			canaryNames(canary), shortSpan(left.Round(time.Second)), until.Format("Mon 2006-01-02 15:04:05 UTC"), plural(waiting, "target"))
	} else {
		fmt.Fprintf(stderr, "%s succeeded more than %s ago: reading the checks again before the other %s\n",
			canaryNames(canary), shortSpan(w.d), plural(waiting, "target"))
	}
	if w.o.output == "json" {
		writeJSON(stdout, fleetWaitEvent{V: engine.EventVersion, Event: "fleet-wait", FleetID: id, Seconds: w.d.Seconds(), Until: until, Canary: canary, Waiting: waiting})
	}
}
