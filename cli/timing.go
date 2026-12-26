package cli

import (
	"context"
	"fmt"
	"io"
	"path"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

const (
	// historyLines is how many lines of one log the timing of a run reads at
	// most, newest first. A log with no earlier run in that many lines has no
	// estimate, which is the same as having none.
	historyLines = 5000
	// siblingLogs is how many logs of other values are tried when this one's
	// values have no earlier run.
	siblingLogs = 3
	// shortestRun is how long an earlier run must have taken for its times to
	// say anything: under it, "about 3s left" is noise.
	shortestRun = 5 * time.Second
)

// loadHistory finds the earlier run to compare a run of the action with: the
// newest run in its log that ended ok, and failing that the newest in one of
// the logs of the same action and target made with other values. A rehearsal
// is compared with a rehearsal, and any other run with another. It is a hint
// for the person running, so a log that can't be read is the same as none.
func loadHistory(ctx context.Context, st store.Store, action []string, tgt *target, values Values, rehearsal bool) *engine.History {
	key := actionKey(action, tgt, values)
	if h := historyOf(ctx, st, key, action, rehearsal, false); h != nil {
		return h
	}
	sib, ok := st.(store.Siblings)
	if !ok || len(values) == 0 {
		return nil
	}
	keys, err := sib.Siblings(ctx, path.Dir(key))
	if err != nil {
		return nil
	}
	tried := 0
	for _, k := range keys {
		if k == key || !isValueKey(path.Base(k)) {
			continue // this log, or the folder of another target or of a sub-action
		}
		if tried++; tried > siblingLogs {
			break
		}
		if h := historyOf(ctx, st, k, action, rehearsal, true); h != nil {
			return h
		}
	}
	return nil
}

// historyOf reads the newest matching run of one log, backward.
func historyOf(ctx context.Context, st store.Store, key string, action []string, rehearsal, other bool) *engine.History {
	runs, err := readAudit(ctx, cappedStore{st, historyLines}, auditLog{key: key, action: action}, runQuery{limit: 1, lines: true, keep: func(r *runInfo) bool {
		// A run whose first line wasn't read is only the end of one.
		return r.hasStart && r.Result == "ok" && r.Reverts == "" && (r.Reason == rehearsalReason) == rehearsal
	}}, "", io.Discard)
	if err != nil || len(runs) == 0 {
		return nil
	}
	h := stepTimes(runs[0].Lines)
	if h.Total < shortestRun {
		return nil // a run that took no time says nothing worth showing
	}
	h.RunAt, h.OtherValues = runs[0].Started, other
	return h
}

// noTime is the time of a line that has none.
const noTime = time.Duration(-1)

// lineTimes is how long each of a run's lines took, in the order of lines. A line
// that ends a step has a time: from the last such line of its invocation, or from
// the invocation's start, to its own, so what a resume waited is in none. A step
// that was skipped or resumed didn't run and has none, and neither has a line
// whose clock is behind the one it is counted from.
func lineTimes(lines []auditLine) []time.Duration {
	times := make([]time.Duration, len(lines))
	var prev time.Time
	for i, l := range lines {
		times[i] = noTime
		switch {
		case l.Run == "start":
			prev = l.Time
		case stepLine(l) && engine.FinalResult(engine.Result(l.Result)):
			if r := engine.Result(l.Result); r != engine.Skipped && r != engine.Resumed && !prev.IsZero() && !l.Time.Before(prev) {
				times[i] = l.Time.Sub(prev)
			}
			prev = l.Time
		}
	}
	return times
}

// stepTimes works out how long each step of a run took from its lines, in time
// order: the sum of what its lines took, over every invocation.
func stepTimes(lines []auditLine) *engine.History {
	h := &engine.History{Steps: map[string]engine.StepTiming{}}
	times := lineTimes(lines)
	for i, l := range lines {
		if !stepLine(l) {
			continue
		}
		t := h.Steps[l.Step]
		if l.Kind != "" || l.Result == string(engine.Awaiting) || l.ConfirmedBy != "" {
			t.Question = true
		}
		if l.Result == string(engine.Parked) {
			t.Parked = true
		}
		t.Last += max(times[i], 0)
		h.Steps[l.Step] = t
	}
	for _, t := range h.Steps {
		if t.Parked {
			continue
		}
		h.Total += t.Last
		if t.Question {
			h.Questions += t.Last
		}
	}
	return h
}

// answered reports whether a person's answer ended l, a gate or a manual step:
// its time is then the wait for them.
func answered(l auditLine) bool {
	return l.Kind != "" && !l.Yes && (l.Result == string(engine.Confirmed) || l.Result == string(engine.Refused))
}

// stepTook is what runs show adds to a step's line for the time it took: nothing
// under a second, or when the line already says how long it waited.
func stepTook(l auditLine, d time.Duration) string {
	switch {
	case d < time.Second || l.Waited != "":
		return ""
	case answered(l):
		return " (" + tookText(d) + " to answer)"
	case l.ConfirmedBy != "":
		return " (took " + tookText(d) + ", the wait for " + l.ConfirmedBy + " included)"
	}
	return " (took " + tookText(d) + ")"
}

// attempts reads the invocations of a run: how many it had, and how long they
// took, each from its start to its last line. ordered is false when the clock
// stepped back anywhere in the run's own lines, which then don't say how long it
// took. A line another command added, to abandon or refuse, is no part of one.
func attempts(lines []auditLine) (n int, busy time.Duration, ordered bool) {
	var start, prev time.Time
	ordered = true
	for _, l := range lines {
		own := stepLine(l) || l.Run == "start" || l.Run == "end" && l.Result != "abandoned"
		if !own {
			continue
		}
		if l.Time.Before(prev) {
			ordered = false
		}
		if l.Run == "start" {
			n++
			start = l.Time
		} else if !start.IsZero() {
			busy += max(l.Time.Sub(prev), 0)
		}
		prev = l.Time
	}
	return n, busy, ordered
}

// tookWords says how long a run took in all, for runs show, the change record and
// runs watch: "" for a run that never started or whose lines can't tell. running
// says the run holds its lock now. The first number is elapsed_seconds.
func (r *runInfo) tookWords(running bool) string {
	n, busy, ordered := attempts(r.Lines)
	if !r.hasStart || !ordered {
		return ""
	}
	total := tookText(r.Ended.Sub(r.Started))
	unfinished := r.Result == "unfinished"
	switch {
	case n > 1 && r.Ended.Sub(r.Started) >= time.Second: // under it, two times under 1s say nothing
		to := "end"
		if unfinished {
			to = "its last line"
		}
		text := fmt.Sprintf("%s from first start to %s, %s of it in its %d attempts", total, to, tookText(busy), n)
		if unfinished && running {
			text += "; still running"
		}
		return text
	case unfinished && running:
		return total + " up to the last line written; still running"
	case unfinished && r.Ended.Sub(r.Started) < time.Second:
		return "under 1s: no end was recorded" // "at least under 1s" says nothing
	case unfinished:
		return "at least " + total + ": no end was recorded"
	}
	var asked time.Duration
	for i, d := range lineTimes(r.Lines) {
		if answered(r.Lines[i]) {
			asked += max(d, 0)
		}
	}
	if asked >= time.Second {
		total += ", " + tookText(asked) + " of it on gates and manual steps"
	}
	return total
}

// cappedStore is a Store whose logs are read backward for no more than n lines.
type cappedStore struct {
	store.Store
	n int
}

func (c cappedStore) Dir(key string) store.Dir { return cappedDir{c.Store.Dir(key), c.n} }

type cappedDir struct {
	store.Dir
	n int
}

func (d cappedDir) Audit() store.Audit { return cappedAudit{d.Dir.Audit(), d.n} }

type cappedAudit struct {
	store.Audit
	n int
}

func (a cappedAudit) ReadBackward(ctx context.Context, fn func(store.Line) bool) error {
	n := 0
	return a.Audit.ReadBackward(ctx, func(l store.Line) bool {
		if n++; n > a.n {
			return false
		}
		return fn(l)
	})
}

// isValueKey says a folder's name is the hash of a set of values (Values.key),
// which is what the logs of one action and target are kept under.
func isValueKey(name string) bool {
	if len(name) != len(Values{}.key()) {
		return false
	}
	for _, c := range name {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
