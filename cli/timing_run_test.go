package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// clockStep is a step that takes as long as *d, on the test's clock.
type clockStep struct {
	name string
	c    *recClock
	d    *time.Duration
}

func (s *clockStep) Name() string                                     { return s.name }
func (s *clockStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }

func (s *clockStep) Lint() []engine.Finding { return []engine.Finding{{Rule: engine.RuleNoCheck}} }
func (s *clockStep) Apply(context.Context, *engine.Env) error {
	s.c.at = s.c.at.Add(*s.d)
	return nil
}

// timedRig is a rehearsal tool with an action whose two steps take as long as the test says.
func timedRig(t *testing.T) (*rehCtx, *time.Duration, *time.Duration) {
	c := newRehCtx(t)
	clock := newRecClock(t)
	a, b := new(time.Duration), new(time.Duration)
	c.tool.extra = []Action{{Name: "timed", Rehearse: &Rehearsal{}, Build: func(Values) ([]engine.Step, error) {
		return []engine.Step{&clockStep{"first", clock, a}, &clockStep{"second", clock, b}}, nil
	}}, {Name: "undoable-timed", Build: func(Values) ([]engine.Step, error) {
		return []engine.Step{engine.Undo(&clockStep{"first", clock, a}, &clockStep{"un-first", clock, a})}, nil
	}}}
	return c, a, b
}

func TestARunSaysHowLongTheStepsTookLastTime(t *testing.T) {
	c, a, b := timedRig(t)
	*a, *b = 72*time.Second, 5*time.Minute
	out, errOut, err := c.run("--target", "stg", "s", "r", "timed")
	if err != nil {
		t.Fatal(err, errOut)
	}
	if strings.Contains(out, "timing") || strings.Contains(out, "left") || strings.Contains(out, "last time") {
		t.Errorf("a first run says something of time:\n%s", out)
	}
	*a, *b = 100*time.Second, time.Minute
	out, errOut, err = c.run("--target", "stg", "s", "r", "timed")
	if err != nil {
		t.Fatal(err, errOut)
	}
	want := "timing from the run of 2026-12-10\n" +
		"applied     first (1m40s, last time 1m12s)\nabout 5m left\n" +
		"applied     second (1m, last time 5m)\n"
	if !strings.HasSuffix(out, want) {
		t.Errorf("second run:\n%s\nwant it to end with:\n%s", out, want)
	}
}

func TestARunInJSONHasTheTimesAsFields(t *testing.T) {
	c, a, b := timedRig(t)
	*a, *b = 72*time.Second, 5*time.Minute
	if _, _, err := c.run("--target", "stg", "s", "r", "timed"); err != nil {
		t.Fatal(err)
	}
	out, _, err := c.run("--target", "stg", "s", "r", "timed", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"last_took":"6m12s"`, `"took":"1m12s","last":"1m12s","left":"5m"`, `"took":"5m","last":"5m"`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in:\n%s", want, out)
		}
	}
}

func TestADryRunSaysHowLongTheLastRunTook(t *testing.T) {
	c, a, b := timedRig(t)
	*a, *b = 72*time.Second, 5*time.Minute
	if _, _, err := c.run("--target", "stg", "s", "r", "timed"); err != nil {
		t.Fatal(err)
	}
	out, _, err := c.run("--target", "stg", "s", "r", "timed", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "the last run of this took 6m12s, on 2026-12-10\n") || strings.Contains(out, "last time") {
		t.Errorf("dry run:\n%s", out)
	}
}

func TestARehearsalSaysHowLongItTookAndHowLongTheLastOneDid(t *testing.T) {
	c, a, b := timedRig(t)
	*a, *b = time.Minute, time.Minute
	// An ordinary run in between is not the last rehearsal.
	if _, _, err := c.run("--target", "stg", "s", "r", "timed"); err != nil {
		t.Fatal(err)
	}
	first := c.rehearse("stg")
	if r := first.rows["s r timed"]; r.Took != "2m" || r.LastTook != "" {
		t.Errorf("first rehearsal: %+v", r)
	}
	*a, *b = 90*time.Second, 40*time.Second
	if _, _, err := c.run("--target", "stg", "s", "r", "timed"); err != nil {
		t.Fatal(err)
	}
	second := c.rehearse("stg")
	if r := second.rows["s r timed"]; r.Took != "2m10s" || r.LastTook != "2m" {
		t.Errorf("second rehearsal: %+v", r)
	}
	out, _, _ := c.run("--target", "stg", "rehearse") // other actions of the tool break, which is its exit code
	if !strings.Contains(out, "ok, 2m10s, last time 2m10s") {
		t.Errorf("text:\n%s", out)
	}
}

func TestARevertAndAReasonOfRehearsalAreNotComparedWithOrdinaryRuns(t *testing.T) {
	c, a, b := timedRig(t)
	*a, *b = time.Minute, time.Minute
	out, _, err := c.run("--target", "stg", "s", "r", "undoable-timed", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	_, id, _ := strings.Cut(out, `"run_id":"`)
	id, _, _ = strings.Cut(id, `"`)
	out, _, err = c.run("--target", "stg", "s", "r", "undoable-timed", "--revert", id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "timing") || strings.Contains(out, "last time") {
		t.Errorf("a revert is timed against the run it undoes:\n%s", out)
	}
	// A run whose reason is rehearsal is a rehearsal's, and has no rehearsal before it.
	out, _, err = c.run("--target", "stg", "s", "r", "undoable-timed", "--reason", rehearsalReason)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "timing") {
		t.Errorf("a rehearsal is timed against an ordinary run:\n%s", out)
	}
}
