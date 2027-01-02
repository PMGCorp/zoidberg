package engine

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/internal/stepkind"
)

// EventVersion is the version of the Event schema. It changes only when a
// change could break a program reading the events: a field removed,
// renamed or given a new meaning. New fields and event kinds don't change
// it.
const EventVersion = 1

// Event is one thing that happened in a run. Env.Events receives them; the
// cli writes them as JSON lines with --output json. Event says which kind:
//
//	start       the run began: RunID, Process, DryRun, Resume, Params, Target,
//	            Reason, Change, Standard, OutsideWindow, Plan
//	credential  a credential was made for the run, or ended: Result is
//	            credential-made, credential-revoked, credential-not-revoked
//	            (with Error) or credential-expired, with Lease, Path and
//	            Expires. Never what the credential holds
//	step-start  a step is about to be checked: Step
//	ask         a manual step or gate needs the operator's answer: Step,
//	            Kind, Text. It comes before the question, and also when the
//	            run can't ask and the step fails. A gate without a Summary
//	            or a Measured text has the plan of the steps up to the next
//	            gate as its Text
//	            A step handed to another person (Options.Handoffs) has
//	            HandedOff, Who and Command instead of a question: the run
//	            waits for them, or stops
//	step        a step's result: Step, Result, and Error when it failed;
//	            Text for a dry run's would-ask; Changes for a would-apply
//	            whose step is a Describer. A step whose Limits allow
//	            several attempts has Attempt, and a "retrying" result,
//	            with Error and Wait, for each attempt that failed but one.
//	            A step with Limits.Poll whose Check says not done has a
//	            "waiting" result, with Wait (how often it checks) and
//	            Within, then "waited" with Checks and Waited, or "failed"
//	            with Checks; a dry run's is "would-wait"
//
// Errors are the same text a person sees, with the same redaction.
type Event struct {
	V       int               `json:"v"`
	Event   string            `json:"event"`
	RunID   string            `json:"run_id,omitempty"`
	Process string            `json:"process,omitempty"`
	DryRun  bool              `json:"dry_run,omitzero"`
	Resume  bool              `json:"resume,omitzero"`
	Params  map[string]string `json:"params,omitempty"`
	// Target is on the start event, and on every event of a run that is one
	// target of a fleet (see Fleet), whose events interleave with the others'.
	Target string `json:"target,omitempty"`
	// Reason is why the run was started, on a start event; why a step was
	// marked done, on a marked-done step.
	Reason string `json:"reason,omitempty"`
	// MarkedBy is who marked the step done, on a marked-done step.
	MarkedBy string `json:"marked_by,omitempty"`
	// Change is the change ticket the run was made under, on a start event.
	Change string `json:"change,omitempty"`
	// Standard is set on a start event of a run made without a plan, as a
	// standard change of its target.
	Standard bool `json:"standard,omitzero"`
	// OutsideWindow is set on a start event of a run that began outside its
	// target's maintenance window, by an override.
	OutsideWindow bool `json:"outside_window,omitzero"`
	// Plan is set on a start event of a run that carries out an approved
	// plan.
	Plan *PlanRef `json:"plan,omitempty"`
	// Reverts is the run a revert undoes, on a start event.
	Reverts string `json:"reverts,omitempty"`
	// Fleet is the fleet run this run is one target of, on a start event.
	Fleet  string `json:"fleet,omitempty"`
	Step   string `json:"step,omitempty"`
	Result Result `json:"result,omitempty"`
	// Kind is "manual" or "gate", for an ask.
	Kind string `json:"kind,omitempty"`
	// Text is a manual step's instruction, or a gate's summary and measured
	// text.
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	// HandedOff says the step is answered by another person: Who may, and
	// Command is what they type. On an ask event, and on a dry run's would-ask.
	HandedOff bool   `json:"handed_off,omitzero"`
	Who       string `json:"who,omitempty"`
	Command   string `json:"command,omitempty"`
	// Lease, Path and Expires are on a credential event: the credential's ID,
	// where it was made and when it ends by itself. The result says what
	// happened to it: credential-made, credential-revoked,
	// credential-not-revoked (with Error) or credential-expired. Never what it
	// holds.
	Lease   string    `json:"lease,omitempty"`
	Path    string    `json:"path,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// Changes says what a dry run's would-apply step would change, one
	// change a line, from its Describe.
	Changes string `json:"changes,omitempty"`
	// Expected and Found are what a not done Check said with [Env.Expected],
	// on a failed, waiting, would-wait, would-apply, parked or would-park
	// step result.
	Expected string `json:"expected,omitempty"`
	Found    string `json:"found,omitempty"`
	// Attempt numbers the attempts of a step that its Limits let be tried
	// more than once, from 1.
	Attempt int `json:"attempt,omitzero"`
	// Wait is how long the runner waits before the next attempt, such as
	// "10s", on a retrying step result; and how often it checks, on a
	// waiting or would-wait one.
	Wait string `json:"wait,omitempty"`
	// Within is how long a waiting or would-wait step waits at most.
	Within string `json:"within,omitempty"`
	// Due is when a parked step is due, on its parked or would-park result: the
	// run ended there, and --resume goes on once it has come.
	Due time.Time `json:"due,omitzero"`
	// Checks is how many times a step with Limits.Poll was checked, and
	// Waited how long it waited, on its waited result, and Checks on its
	// failed one.
	Checks int    `json:"checks,omitzero"`
	Waited string `json:"waited,omitempty"`
	// Scope is on the events of a step of a process that another uses: the
	// name the outer process gave the use, such as "standby", which the step's
	// name starts with; "outer/inner" when uses nest.
	Scope string `json:"scope,omitempty"`
	// ScopePath is the command path of the process the step is of, such as
	// "db replica rebuild", so a use counts as a run of that process.
	ScopePath string `json:"scope_path,omitempty"`
	// LastRunAt, LastValues, LastTook and LastQuestions are on the start event
	// of a run that has an earlier run to compare with (Options.History): when
	// that run started, "other" when it was made with other values than this
	// one's (and absent for the same values), how long its steps took in all,
	// and how much of that was questions, as lengths of time such as "4m10s".
	LastRunAt     time.Time `json:"last_run_at,omitzero"`
	LastValues    string    `json:"last_values,omitempty"`
	LastTook      string    `json:"last_took,omitempty"`
	LastQuestions string    `json:"last_questions,omitempty"`
	// Took, Last and Left are on a step event of a run that has an earlier run
	// to compare with, once the step has ended: how long the step took this
	// time (from the end of the step before it, or the start), how long it took
	// in the earlier run (not on a step that run parked at, or didn't have), and
	// about how long the steps still to come took in it, as lengths of time
	// such as "1m12s". LeftNotCounting says what Left leaves out: "questions"
	// and "a parked wait". Left is not on the last step.
	Took            string   `json:"took,omitempty"`
	Last            string   `json:"last,omitempty"`
	Left            string   `json:"left,omitempty"`
	LeftNotCounting []string `json:"left_not_counting,omitempty"`
	// other says the earlier run was made with other values, for the text.
	other bool
}

// writeText writes an event as the text a person reads, which is what a
// run prints when Env.Events is nil: one line per step result.
func writeText(out io.Writer, e Event) {
	switch e.Event {
	case "start":
		writeTimingSource(out, e)
		return
	case "step":
	default:
		return
	}
	// The step's line, with what it says of its time on its first line, and
	// then about how long is left.
	var line bytes.Buffer
	writeStepText(&line, e)
	text := line.String()
	if t := timingText(e); t != "" && e.Result != Skipped && e.Result != Resumed {
		first, rest, _ := strings.Cut(text, "\n")
		text = first + t + "\n" + rest
	}
	io.WriteString(out, text)
	// A step skipped as done has no time to compare, and a resume would say it for every one.
	if (e.Left != "" || len(e.LeftNotCounting) > 0) && e.Result != Skipped && e.Result != Resumed {
		left := "about " + approx(wholeSeconds(e.Left)) + " left"
		if e.Left == "" || wholeSeconds(e.Left) == 0 {
			left = "no step left took time last time"
		}
		if e.other {
			fmt.Fprintf(out, "%s%s, from a run with other values\n", left, notCounting(e.LeftNotCounting))
		} else {
			fmt.Fprintf(out, "%s%s\n", left, notCounting(e.LeftNotCounting))
		}
	}
}

// writeTimingSource says, before the first step, which run the times are from,
// and for a dry run, how long that run took.
func writeTimingSource(out io.Writer, e Event) {
	if e.LastRunAt.IsZero() {
		return
	}
	with := ""
	if e.LastValues != "" {
		with = ", with other values"
	}
	date := e.LastRunAt.UTC().Format("2006-01-02")
	if !e.DryRun {
		fmt.Fprintf(out, "timing from the run of %s%s\n", date, with)
		return
	}
	took := "the last run of this took " + e.LastTook
	if q := wholeSeconds(e.LastQuestions); q > 0 {
		took += fmt.Sprintf(" (%s of it was questions)", e.LastQuestions)
	}
	fmt.Fprintf(out, "%s, on %s%s\n", took, date, with)
}

func writeStepText(out io.Writer, e Event) {
	// A step's name can be made from data, such as a list a server sent.
	step := printable.Line(e.Step)
	words := expectation{printable.Line(e.Expected), printable.Line(e.Found)}.String()
	// before is the words ahead of what a parked step's line says.
	before := ""
	if words != "" {
		before = words + "; "
	}
	switch e.Result {
	case Unknown:
		fmt.Fprintf(out, "%-11s %s (%s)\n", e.Result, step, printable.Line(e.Error))
	case WouldAsk:
		fmt.Fprintf(out, "%-11s %s\n", e.Result, step)
		indent(out, e.Text)
	case WouldApply:
		fmt.Fprintf(out, "%-11s %s\n", e.Result, step)
		indent(out, cmp.Or(e.Changes, words))
	case Waiting:
		fmt.Fprintf(out, "%-11s %s (%s; checking every %s for up to %s)\n", e.Result, step, cmp.Or(words, "not done"), e.Wait, e.Within)
	case WouldWait:
		fmt.Fprintf(out, "%-11s %s (%s; would check every %s for up to %s)\n", e.Result, step, cmp.Or(words, "not done"), e.Wait, e.Within)
	case Parked:
		fmt.Fprintf(out, "%-11s %s (%suntil %s)\n", e.Result, step, before, e.Due.UTC().Format("Mon 2006-01-02 15:04 UTC"))
	case WouldPark:
		fmt.Fprintf(out, "%-11s %s (%swould park until %s)\n", e.Result, step, before, e.Due.UTC().Format("Mon 2006-01-02 15:04 UTC"))
	case NotUndone:
		why := "it has no undo"
		if e.Error == stepkind.Gone {
			why = e.Error
		}
		fmt.Fprintf(out, "%-11s %s (%s)\n", e.Result, step, why)
	case MarkedDone:
		fmt.Fprintf(out, "%-11s %s (by hand, by %s: %s)\n", e.Result, step, printable.Line(e.MarkedBy), printable.Line(e.Reason))
	case Waited:
		fmt.Fprintf(out, "%-11s %s (done after %s, %d checks)\n", e.Result, step, e.Waited, e.Checks)
	case Retrying:
		fmt.Fprintf(out, "%-11s %s (attempt %d failed: %s; next in %s)\n", e.Result, step, e.Attempt, printable.Line(e.Error), e.Wait)
	default:
		if e.Attempt > 1 {
			fmt.Fprintf(out, "%-11s %s (attempt %d)\n", e.Result, step, e.Attempt)
		} else {
			fmt.Fprintf(out, "%-11s %s\n", e.Result, step)
		}
	}
}
