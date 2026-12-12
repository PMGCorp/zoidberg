package engine

import (
	"fmt"
	"strings"
	"time"
)

// StepTiming is how long a step took in an earlier run, from the audit log.
type StepTiming struct {
	// Last is the step's time: the sum of its spans, one for each invocation of
	// the run that wrote a final line for it, each from the invocation's
	// previous final line (or its start) to the step's own.
	Last time.Duration
	// Question says the step asked a person (a manual step, a gate, a step
	// handed to another person). Its time is shown but is not counted in the
	// time left.
	Question bool
	// Parked says the step parked the run. What it waited was a time somebody
	// set, not how long the step takes, so it has no last time and is not
	// counted in the time left either.
	Parked bool
}

// History is what the earlier run of the same process says about how long its
// steps took. It is a hint, never a reason to stop a run.
type History struct {
	// RunAt is when the earlier run started.
	RunAt time.Time
	// OtherValues says the earlier run was made with other values than this one.
	OtherValues bool
	// Steps are the earlier run's steps by name.
	Steps map[string]StepTiming
	// Total is the sum of the earlier run's step times, Questions the part of it
	// that was questions.
	Total, Questions time.Duration
}

// FinalResult says a result ends a step. The others (waiting, retrying,
// awaiting, a credential's) come while a step is still being done.
func FinalResult(r Result) bool {
	switch r {
	case Applied, Skipped, Resumed, Confirmed, Refused, Waited, Failed, Parked, NotUndone, Unknown:
		return true
	}
	return false
}

// left is the time the steps still to run took last time, and what it leaves
// out: a step that asks a person, or that parks, is not counted. A step the
// earlier run didn't have adds nothing.
func (h *History) left(rest []Step) (time.Duration, []string) {
	var d time.Duration
	var questions, parked bool
	for _, s := range rest {
		t, known := h.Steps[s.Name()]
		if _, asks := s.(question); asks || known && t.Question {
			questions = true
			continue
		}
		if known && t.Parked {
			parked = true
			continue
		}
		if known {
			d += t.Last
		}
	}
	var not []string
	if questions {
		not = append(not, "questions")
	}
	if parked {
		not = append(not, "a parked wait")
	}
	return d, not
}

// approx writes a length of time roughly, for "about 4m left".
func approx(d time.Duration) string {
	switch {
	case d < time.Minute:
		return short(d.Round(5 * time.Second))
	case d < time.Hour:
		return short(d.Round(time.Minute))
	}
	return short(d.Round(5 * time.Minute))
}

// notCounting says what a time left leaves out, for the text.
func notCounting(not []string) string {
	if len(not) == 0 {
		return ""
	}
	return ", not counting " + strings.Join(not, " or ")
}

// timingText is what a step's line says of its time, when either is a second
// or more: a step that took no time says nothing.
func timingText(e Event) string {
	if e.Took == "" && e.Last == "" {
		return ""
	}
	if wholeSeconds(e.Took) == 0 && wholeSeconds(e.Last) == 0 {
		return ""
	}
	label := "last time"
	if e.other {
		label = "last time, with other values"
	}
	switch {
	case e.Last == "":
		return fmt.Sprintf(" (%s)", e.Took)
	case e.Took == "":
		return fmt.Sprintf(" (%s %s)", label, e.Last)
	}
	return fmt.Sprintf(" (%s, %s %s)", e.Took, label, e.Last)
}

func wholeSeconds(s string) time.Duration {
	d, _ := time.ParseDuration(s)
	return d.Round(time.Second)
}

// Length writes a length of time to the second, such as "1m12s", as the events do.
func Length(d time.Duration) string { return short(d.Round(time.Second)) }

// WholeSeconds reads a length of time as the events write it, to the second.
func WholeSeconds(s string) time.Duration { return wholeSeconds(s) }
