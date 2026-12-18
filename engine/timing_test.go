package engine

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// slowStep is a step that takes the time its clock is moved by.
type slowStep struct {
	name  string
	clock *time.Time
	takes time.Duration
	done  bool
}

func (s *slowStep) Name() string                              { return s.name }
func (s *slowStep) Check(context.Context, *Env) (bool, error) { return s.done, nil }
func (s *slowStep) Apply(context.Context, *Env) error {
	*s.clock = s.clock.Add(s.takes)
	s.done = true
	return nil
}

type timingRig struct {
	clock time.Time
	r     *Runner
}

func newTimingRig(t *testing.T, hist *History, steps ...func(*time.Time) Step) *timingRig {
	rig := &timingRig{clock: time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)}
	var ss []Step
	for _, f := range steps {
		ss = append(ss, f(&rig.clock))
	}
	dir := t.TempDir()
	rig.r = &Runner{Steps: ss, Options: Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl")}, now: func() time.Time { return rig.clock }}
	if hist != nil {
		rig.r.History = func(context.Context) *History { return hist }
	}
	return rig
}

func slow(name string, d time.Duration) func(*time.Time) Step {
	return func(c *time.Time) Step { return &slowStep{name: name, clock: c, takes: d} }
}

func lastRun() *History {
	return &History{
		RunAt: time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC),
		Steps: map[string]StepTiming{
			"a": {Last: 72 * time.Second},
			"b": {Last: 10 * time.Minute},
			"c": {Last: 2 * time.Minute, Question: true},
			"d": {Last: 30 * time.Second},
			"p": {Last: 20 * time.Hour, Parked: true},
		},
		Total: 13*time.Minute + 44*time.Second, Questions: 2 * time.Minute,
	}
}

func steps2(e []Event) []Event {
	var out []Event
	for _, ev := range e {
		if ev.Event == "start" || ev.Event == "step" {
			out = append(out, ev)
		}
	}
	return out
}

func TestTimingEventsSayHowLongAStepTookAndWhatIsLeft(t *testing.T) {
	rig := newTimingRig(t, lastRun(), slow("a", 100*time.Second), slow("b", 5*time.Second), slow("c", 0), slow("d", time.Second), slow("new", time.Minute))
	var events []Event
	if err := rig.r.Run(t.Context(), &Env{Events: collect(&events)}); err != nil {
		t.Fatal(err)
	}
	ev := steps2(events)
	if s := ev[0]; s.LastRunAt.IsZero() || s.LastTook != "13m44s" || s.LastQuestions != "2m" || s.LastValues != "" {
		t.Errorf("start: %+v", s)
	}
	type row struct{ took, last, left string }
	var got []row
	var not [][]string
	for _, e := range ev[1:] {
		got = append(got, row{e.Took, e.Last, e.Left})
		not = append(not, e.LeftNotCounting)
	}
	// b takes 5s now against 10m; c is a question, so it isn't counted; "new" wasn't in the last run.
	want := []row{{"1m40s", "1m12s", "10m30s"}, {"5s", "10m", "30s"}, {"0s", "2m", "30s"}, {"1s", "30s", ""}, {"1m", "", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("took, last, left:\n%v\nwant:\n%v", got, want)
	}
	if !reflect.DeepEqual(not[0], []string{"questions"}) || !reflect.DeepEqual(not[1], []string{"questions"}) || len(not[2]) != 0 {
		t.Errorf("left_not_counting: %v", not)
	}
}

func TestTimingWithNoHistoryAddsNothing(t *testing.T) {
	for _, hist := range []*History{nil} {
		rig := newTimingRig(t, hist, slow("a", time.Minute))
		var events []Event
		var out bytes.Buffer
		if err := rig.r.Run(t.Context(), &Env{Events: collect(&events)}); err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Took != "" || e.Last != "" || e.Left != "" || !e.LastRunAt.IsZero() || e.LastTook != "" {
				t.Errorf("event has timing with no history: %+v", e)
			}
		}
		rig2 := newTimingRig(t, nil, slow("a", time.Minute))
		if err := rig2.r.Run(t.Context(), &Env{Out: &out}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "time") || strings.Contains(out.String(), "left") {
			t.Errorf("text has timing with no history:\n%s", out.String())
		}
	}
}

func TestTimingText(t *testing.T) {
	h := lastRun()
	rig := newTimingRig(t, h, slow("a", 100*time.Second), slow("c", 0), slow("d", time.Second))
	var out bytes.Buffer
	if err := rig.r.Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	want := "timing from the run of 2026-12-10\n" +
		"applied     a (1m40s, last time 1m12s)\nabout 30s left, not counting questions\n" +
		"applied     c (0s, last time 2m)\nabout 30s left\n" +
		"applied     d (1s, last time 30s)\n"
	if got := out.String(); got != want {
		t.Errorf("text:\n%q\nwant:\n%q", got, want)
	}
}

func TestTimingTextLabelsOtherValues(t *testing.T) {
	h := lastRun()
	h.OtherValues = true
	rig := newTimingRig(t, h, slow("a", 100*time.Second), slow("d", time.Second))
	var out, events bytes.Buffer
	_ = events
	if err := rig.r.Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	want := "timing from the run of 2026-12-10, with other values\n" +
		"applied     a (1m40s, last time, with other values 1m12s)\nabout 30s left, from a run with other values\n" +
		"applied     d (1s, last time, with other values 30s)\n"
	if got := out.String(); got != want {
		t.Errorf("text:\n%q\nwant:\n%q", got, want)
	}
}

func TestTimingAParkedWaitHasNoLastTimeAndIsNotCounted(t *testing.T) {
	rig := newTimingRig(t, lastRun(), slow("a", time.Second), slow("p", time.Second), slow("d", time.Second))
	var events []Event
	if err := rig.r.Run(t.Context(), &Env{Events: collect(&events)}); err != nil {
		t.Fatal(err)
	}
	ev := steps2(events)
	if ev[1].Left != "30s" || !reflect.DeepEqual(ev[1].LeftNotCounting, []string{"a parked wait"}) {
		t.Errorf("after a: %+v", ev[1])
	}
	if ev[2].Last != "" {
		t.Errorf("a parked step shows a last time: %q", ev[2].Last)
	}
}

func TestTimingDryRunHasTheLastRunOnceAndNoStepTimes(t *testing.T) {
	rig := newTimingRig(t, lastRun(), slow("a", time.Minute))
	var events []Event
	var out bytes.Buffer
	if err := rig.r.Run(t.Context(), &Env{DryRun: true, Out: &out, Events: collect(&events)}); err != nil {
		t.Fatal(err)
	}
	for _, e := range steps2(events)[1:] {
		if e.Took != "" || e.Last != "" || e.Left != "" {
			t.Errorf("dry run step has times: %+v", e)
		}
	}
	rig = newTimingRig(t, lastRun(), slow("a", time.Minute))
	out.Reset()
	if err := rig.r.Run(t.Context(), &Env{DryRun: true, Out: &out}); err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(out.String(), "\n"); first != "the last run of this took 13m44s (2m of it was questions), on 2026-12-10" {
		t.Errorf("dry run line: %q", first)
	}
}

func TestTimingStampsTheAuditLinesWithTheClockItMeasuresBy(t *testing.T) {
	rig := newTimingRig(t, lastRun(), slow("a", 100*time.Second))
	if err := rig.r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	recs := readAuditAll(t, rig.r.AuditPath)
	var start, step time.Time
	for _, r := range recs {
		switch {
		case r.Run == "start":
			start = r.Time
		case r.Step == "a" && r.Result == Applied:
			step = r.Time
		}
	}
	if got := step.Sub(start); got != 100*time.Second {
		t.Errorf("the step's line is %v after the start line, want 1m40s", got)
	}
}

func TestFinalResultIsTheResultsThatEndAStep(t *testing.T) {
	for _, r := range []Result{Applied, Skipped, Resumed, Confirmed, Refused, Waited, Failed, Parked, NotUndone, Unknown} {
		if !FinalResult(r) {
			t.Errorf("%s ends a step", r)
		}
	}
	for _, r := range []Result{Awaiting, MarkedDone, "waiting", "retrying", "credential-made"} {
		if FinalResult(r) {
			t.Errorf("%s doesn't end a step", r)
		}
	}
}

func TestTimingASecondOfNothingSaysNothing(t *testing.T) {
	h := &History{Steps: map[string]StepTiming{"a": {Last: 0}, "d": {Last: 30 * time.Second}}, Total: 30 * time.Second}
	rig := newTimingRig(t, h, slow("a", 0), slow("d", time.Second))
	var out bytes.Buffer
	if err := rig.r.Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if want := "applied     a\nabout 30s left\napplied     d (1s, last time 30s)\n"; out.String() != want {
		t.Errorf("%q\nwant %q", out.String(), want)
	}
}

func TestTimingASkippedStepShowsNoTimesInTheText(t *testing.T) {
	h := &History{Steps: map[string]StepTiming{"a": {Last: time.Minute}, "d": {Last: 30 * time.Second}}, Total: 90 * time.Second}
	rig := newTimingRig(t, h, func(c *time.Time) Step { return &slowStep{name: "a", clock: c, done: true} }, slow("d", time.Second))
	var out bytes.Buffer
	if err := rig.r.Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if want := "skipped     a\napplied     d (1s, last time 30s)\n"; out.String() != want {
		t.Errorf("%q\nwant %q", out.String(), want)
	}
}

func TestTimingLeftThatRoundsToNothingIsNotSaid(t *testing.T) {
	h := &History{Steps: map[string]StepTiming{"a": {Last: time.Minute}, "d": {Last: 400 * time.Millisecond}}, Total: time.Minute}
	rig := newTimingRig(t, h, slow("a", time.Second), slow("d", time.Second))
	var out bytes.Buffer
	if err := rig.r.Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "left") {
		t.Errorf("%q", out.String())
	}
}

type failingStep struct{ name string }

func (f failingStep) Name() string                              { return f.name }
func (f failingStep) Check(context.Context, *Env) (bool, error) { return false, nil }

func (f failingStep) Lint() []Finding                   { return []Finding{{Rule: RuleNoCheck}} }
func (f failingStep) Apply(context.Context, *Env) error { return errors.New("no") }

func TestTimingASentenceOfTimeLeftIsNotSaidAfterAStepThatStoppedTheRun(t *testing.T) {
	rig := newTimingRig(t, lastRun(), slow("a", time.Second), func(*time.Time) Step { return failingStep{"b"} }, slow("d", time.Second))
	var events []Event
	var out bytes.Buffer
	if err := rig.r.Run(t.Context(), &Env{Out: &out, Events: collect(&events)}); err == nil {
		t.Fatal("no failure")
	}
	for _, e := range steps2(events) {
		if e.Step == "b" && (e.Left != "" || len(e.LeftNotCounting) > 0) {
			t.Errorf("left after a failed step: %+v", e)
		}
	}
	rig = newTimingRig(t, lastRun(), slow("a", time.Second), func(*time.Time) Step { return failingStep{"b"} }, slow("d", time.Second))
	if err := rig.r.Run(t.Context(), &Env{Out: &out}); err == nil || strings.Count(out.String(), "left") != 1 {
		t.Errorf("left is said after the failed step:\n%s", out.String())
	}
}

func TestTimingNothingIsLeftToSayAfterARefusedGate(t *testing.T) {
	rig := newTimingRig(t, lastRun(), slow("a", time.Second), func(*time.Time) Step { return &Gate{StepName: "go", Summary: "Changes things."} }, slow("d", time.Second))
	var events []Event
	_ = rig.r.Run(t.Context(), &Env{Events: collect(&events), In: strings.NewReader("no\n"), Prompt: &bytes.Buffer{}})
	for _, e := range steps2(events) {
		if e.Step == "go" && e.Left != "" {
			t.Errorf("left after a refused gate: %+v", e)
		}
	}
}

func TestTimingTimeLeftIsSaidAfterAConfirmedGateAndAWaitedStep(t *testing.T) {
	for name, mid := range map[string]struct {
		step   func(*time.Time) Step
		result Result
	}{
		"confirmed": {func(*time.Time) Step { return &Gate{StepName: "b", Summary: "Changes things."} }, Confirmed},
		"waited": {func(*time.Time) Step {
			return Limit(&flaky{name: "b", checks: []checkAnswer{{}, {done: true}}, applies: []error{nil}}, Limits{Poll: time.Millisecond, Within: time.Minute})
		}, Waited},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newTimingRig(t, lastRun(), slow("a", time.Second), mid.step, slow("d", time.Second))
			var events []Event
			if err := rig.r.Run(t.Context(), &Env{Events: collect(&events), Yes: true}); err != nil {
				t.Fatal(err)
			}
			for _, e := range steps2(events) {
				if e.Step == "b" && e.Result == mid.result && e.Left == "" {
					t.Errorf("no time left after a %s step: %+v", mid.result, e)
				}
				if e.Step == "b" && e.Result == mid.result {
					return
				}
			}
			t.Errorf("no %s result: %+v", mid.result, steps2(events))
		})
	}
}

func TestTimingTheStartSaysUTC(t *testing.T) {
	h := lastRun()
	h.RunAt = time.Date(2026, 12, 10, 3, 0, 0, 0, time.FixedZone("x", 3600))
	rig := newTimingRig(t, h, slow("a", time.Second))
	var events []Event
	if err := rig.r.Run(t.Context(), &Env{Events: collect(&events)}); err != nil {
		t.Fatal(err)
	}
	s := steps2(events)[0]
	if s.LastRunAt.Location() != time.UTC {
		t.Errorf("%v", s.LastRunAt)
	}
}
