package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// What a run is doing now, as far as its history and its lock say.
const (
	nowRunning = "running" // a process holds its lock
	nowStopped = "stopped" // it wrote no end and nothing holds its lock
	nowUnknown = "unfinished"
	nowWaiting = "waiting" // a step waits for another person
)

// runNow is what a run that isn't over is doing. The zero value is a run with
// nothing to add to its result.
type runNow struct {
	state string
	step  string // the step it is at, or waits at; "" when that can't be told
	num   int    // the step's number, 0 when the steps aren't known
	of    int
	after string // the last step that was done
	since time.Time
	who   string // who may answer a waiting step
	asks  bool   // the step may be asking in its own terminal
	over  bool   // waiting, and the run that asked has ended
	// unseen is over with an answer that would not be in the run's log: it is
	// kept under its writer's name, and only the run reads it there.
	unseen bool
	held   bool // the run holds its lock now
}

// lockState is what a probe of a run's lock found.
type lockState int

const (
	lockUnknown lockState = iota // not probed, or it couldn't be read
	lockFree
	lockHeld
)

// lockOf probes the lock of r's log, only for a run that wrote no end: the
// others are over whatever holds it.
func lockOf(ctx context.Context, st store.Store, r *runInfo) lockState {
	if r.Result != "unfinished" {
		return lockUnknown
	}
	switch err := st.Dir(r.log).Held(ctx); {
	case err == nil:
		return lockFree
	case errors.Is(err, store.ErrLocked):
		return lockHeld
	}
	return lockUnknown
}

// probe is lockOf for a run that was read before its lock was asked. A run can
// end between the two, so when the lock is free its log is read once more, and
// the run returned is that newer reading: it stopped only if it still has no end,
// and it wasn't resumed in the meantime.
func probe(ctx context.Context, st store.Store, r *runInfo) (*runInfo, lockState) {
	lock := lockOf(ctx, st, r)
	if lock != lockFree {
		return r, lock
	}
	runs, err := readAudit(ctx, st, auditLog{key: r.log, action: r.path},
		runQuery{limit: 1, lines: true, keep: func(x *runInfo) bool { return x.ID == r.ID }},
		stateRunID(ctx, st.Dir(r.log)), io.Discard) // the first read said what it skipped
	if err != nil || len(runs) != 1 {
		return r, lockUnknown
	}
	runs[0].RevertedBy, runs[0].revertResults = r.RevertedBy, r.revertResults
	// A resume since the lock was asked makes "free" old news.
	if starts(runs[0].Lines) > starts(r.Lines) {
		lock = lockUnknown
	}
	return runs[0], lock
}

// starts is how often a run with these lines was started: once, and once for each resume.
func starts(lines []auditLine) (n int) {
	for _, l := range lines {
		if l.Run == "start" {
			n++
		}
	}
	return n
}

// stepLine reports whether l is the run's own record of one of its steps, and
// not of a credential or of another person's answer.
func stepLine(l auditLine) bool { return l.Step != "" && l.Run == "" && l.Via == "" && l.Lease == "" }

// now says what r is doing. steps is the run's list of steps, or nil when this
// tool can't tell which ran.
func (r *runInfo) now(lock lockState, steps []engine.Step) runNow {
	if r.Result != "unfinished" && r.Result != "failed" {
		return runNow{}
	}
	n := runNow{held: lock == lockHeld && r.Resumable}
	switch {
	case r.Result != "unfinished":
		n.over = true
	case lock == lockHeld && r.Resumable:
		n.state = nowRunning
	case lock == lockFree:
		n.state, n.over = nowStopped, true
	default:
		n.state = nowUnknown
	}
	number := func(step string) {
		n.step, n.of = step, len(steps)
		n.num = 1 + slices.IndexFunc(steps, func(s engine.Step) bool { return s.Name() == step })
		if n.num == 0 {
			n.of = 0
		}
	}

	// A step handed to another person waits until they answer, or a line of the
	// run's says more, whether the run is still there or gave up waiting.
	answered := false
	own := slices.DeleteFunc(slices.Clone(r.Lines), func(l auditLine) bool { return !stepLine(l) })
	if len(own) > 0 {
		last := own[len(own)-1]
		if last.Result == string(engine.Awaiting) {
			answered = awaitingStep(r.Lines, last.Step, func(auditLine) bool { return true }) == nil
		}
		if last.Result == string(engine.Awaiting) && !answered && r.FailedStep != last.Step {
			n.state, n.who, n.since = nowWaiting, last.Who, last.Time
			number(last.Step)
			n.unseen = n.over && last.Ask != ""
			return n
		}
	}
	if r.Result != "unfinished" {
		return runNow{}
	}

	// Since the last start: a resume writes a line again for what was done.
	done := map[string]bool{}
	ending := false
	for _, l := range r.Lines {
		switch {
		case l.Run == "start":
			clear(done)
			ending, n.after, n.since = false, "", l.Time
		case stepLine(l) && engine.FinalResult(engine.Result(l.Result)):
			done[l.Step], n.since = true, l.Time
			if l.Result == string(engine.Failed) || l.Result == string(engine.Refused) {
				ending, n.step = true, l.Step
			} else {
				n.after = l.Step
			}
		}
	}
	if ending {
		n.after, n.step = n.step, ""
		return n
	}
	if i := slices.IndexFunc(steps, func(s engine.Step) bool { return !done[s.Name()] }); i >= 0 {
		number(steps[i].Name())
		switch steps[i].(type) {
		case *engine.Manual, *engine.Gate:
			n.asks = n.state != nowStopped && !answered
		}
	}
	return n
}

// text is n in a line, at the time at. It is "" for a run with nothing to add.
func (n runNow) text(at time.Time) string {
	if n.state == "" {
		return ""
	}
	took := timeText(max(at.Sub(n.since), 0).Seconds())
	step := n.step
	if n.num > 0 {
		step = fmt.Sprintf("%s (step %d of %d)", n.step, n.num, n.of)
	}
	switch n.state {
	case nowWaiting:
		if n.unseen {
			return fmt.Sprintf("ended while waiting for %s to confirm %s; their answer, if given, isn't shown here: resume it to go on", dash(n.who), n.step)
		}
		text := fmt.Sprintf("waiting for %s to confirm %s, %s", dash(n.who), n.step, took)
		if n.over {
			text += " (the run has ended: resume it after their answer)"
		}
		return text
	case nowStopped:
		switch {
		case step != "":
			return "stopped at " + step + ": no end recorded"
		case n.after != "":
			return "stopped after " + n.after + ": no end recorded"
		}
		return "stopped before any step: no end recorded"
	}
	var text string
	switch {
	case step != "" && n.state == nowRunning:
		text = fmt.Sprintf("running: %s, %s", step, took)
	case step != "":
		text = "unfinished, at " + step
	case n.after != "":
		text = n.state + ", after " + n.after
	default:
		text = n.state
	}
	if n.asks {
		text += "; it may be asking in its own terminal"
	}
	return text
}

// notStarted are the steps of the list that the run has no line for, leaving out
// the one it is at.
func (r *runInfo) notStarted(n runNow, steps []engine.Step) []string {
	if ranThrough(r.Result) {
		return nil
	}
	seen := map[string]bool{n.step: true}
	for _, l := range r.Lines {
		if stepLine(l) {
			seen[l.Step] = true
		}
	}
	var rest []string
	for _, s := range steps {
		if !seen[s.Name()] {
			rest = append(rest, s.Name())
		}
	}
	return rest
}

// stepsOf is the list of steps of the run or saved plan with fingerprint ran,
// built as answerRun builds it, or nil when this tool's action isn't the one
// that ran: what the fingerprint says.
func (g *globals) stepsOf(action, target, ran string, params map[string]string) []engine.Step {
	i := slices.IndexFunc(g.all, func(c checkItem) bool { return strings.Join(c.path, " ") == action })
	if i < 0 || ran == "" {
		return nil
	}
	act := g.all[i].act
	steps := act.Steps
	if act.Build != nil {
		steps = quietBuild(act, Values(maps.Clone(params)))
	}
	return asRan(act.Version, steps, target, ran)
}

// asRan is steps as the run with fingerprint ran had them, or nil when it had
// others.
func asRan(version string, steps []engine.Step, target, ran string) []engine.Step {
	if engine.Fingerprint(version, steps) == ran {
		return steps
	}
	// A target that asks for a yes adds a gate first. Only its name is in the
	// fingerprint, so the targets file isn't read for it.
	if target != "" {
		steps = append([]engine.Step{&engine.Gate{StepName: "target " + target}}, steps...)
		if engine.Fingerprint(version, steps) == ran {
			return steps
		}
	}
	return nil
}

// quietBuild is act.Build with a run's own values, giving no steps when it
// fails or panics: the list is only for showing.
func quietBuild(act Action, values Values) (steps []engine.Step) {
	defer func() {
		if recover() != nil {
			steps = nil
		}
	}()
	steps, err := act.Build(values)
	if err != nil {
		return nil
	}
	return steps
}
