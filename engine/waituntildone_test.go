package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// counter is a check that answers not done until it has been asked n times.
func counter(n int, calls *int) func(context.Context, *Env) (bool, error) {
	return func(context.Context, *Env) (bool, error) {
		*calls++
		return *calls >= n, nil
	}
}

// A step made with WaitUntilDone behaves as the same check given to Limit with the same limits does: it
// checks again every Poll, never applies, and the audit says it waited.
func TestWaitUntilDoneWaitsAndNeverApplies(t *testing.T) {
	var calls int
	recs, err := runLimited(t, WaitUntilDone("export", "the export is done", counter(3, &calls), Limits{Poll: 10 * time.Millisecond, Within: time.Minute}))
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(recs) != 1 || recs[0].Result != Waited || recs[0].Checks != 3 {
		t.Errorf("%d checks, audit %+v; want 3 checks and one waited step", calls, recs)
	}
}

func TestWaitUntilDoneDoneAtOnceAndDeadline(t *testing.T) {
	var calls int
	recs, err := runLimited(t, WaitUntilDone("export", "x", counter(1, &calls), Limits{Poll: time.Hour, Within: time.Hour}))
	if err != nil || len(recs) != 1 || recs[0].Result != Skipped {
		t.Errorf("err %v, audit %+v; want skipped", err, recs)
	}
	never := func(context.Context, *Env) (bool, error) { return false, nil }
	_, err = runLimited(t, WaitUntilDone("export", "x", never, Limits{Poll: 10 * time.Millisecond, Within: 50 * time.Millisecond}))
	if notDone, ok := errors.AsType[*NotDoneError](err); !ok || notDone.After != 50*time.Millisecond {
		t.Errorf("err = %v, want a *NotDoneError after 50ms", err)
	}
}

// A dry run checks once and says it would wait, with no apply text.
func TestWaitUntilDoneDryRun(t *testing.T) {
	var calls int
	events, err := stepEvents(t, t.Context(), WaitUntilDone("rollout", "x", counter(9, &calls), Limits{Poll: 15 * time.Second, Within: 20 * time.Minute}), &Env{DryRun: true})
	if err != nil || calls != 1 || len(events) != 1 || events[0].Result != WouldWait || events[0].Wait != "15s" || events[0].Within != "20m" {
		t.Errorf("err %v, %d checks, events %+v", err, calls, events)
	}
}

// The docs say what is waited for and that nothing is applied, through Purpose and Limit as for any step;
// the limits are the ones given, Park included.
func TestWaitUntilDoneDocsAndLimits(t *testing.T) {
	l := Limits{Poll: time.Hour, Within: 6 * time.Hour, Park: true, Attempts: 2, Wait: time.Second}
	s := Purpose(WaitUntilDone("rollout", "the Deployment is rolled out", func(context.Context, *Env) (bool, error) { return true, nil }, l), "the new image serves")
	doc, ok := s.(Documented)
	if !ok || doc.Doc() != "check: the Deployment is rolled out\napply: none, the run waits for it" {
		t.Errorf("doc = %v", s)
	}
	if got := LimitsOf(s); got != l {
		t.Errorf("limits = %+v, want %+v", got, l)
	}
	if got := PurposeOf(s); got != "the new image serves" {
		t.Errorf("purpose = %q", got)
	}
	plain := WaitUntilDone("w", "", func(context.Context, *Env) (bool, error) { return true, nil }, Limits{Poll: time.Second, Within: time.Minute})
	if got := plain.(Documented).Doc(); !strings.HasSuffix(got, "apply: none, the run waits for it") {
		t.Errorf("doc without a description = %q", got)
	}
}

// A wait that cannot wait is refused when it is built, not when the run reaches it.
func TestWaitUntilDoneRefusesWhatCannotWait(t *testing.T) {
	ok := func(context.Context, *Env) (bool, error) { return true, nil }
	for name, build := range map[string]func(){
		"no limits":       func() { WaitUntilDone("w", "x", ok, Limits{}) },
		"Poll alone":      func() { WaitUntilDone("w", "x", ok, Limits{Poll: time.Second}) },
		"Within alone":    func() { WaitUntilDone("w", "x", ok, Limits{Within: time.Minute}) },
		"only a timeout":  func() { WaitUntilDone("w", "x", ok, Limits{Timeout: time.Minute}) },
		"NoVerify":        func() { WaitUntilDone("w", "x", ok, Limits{Poll: time.Second, Within: time.Minute, NoVerify: true}) },
		"negative Within": func() { WaitUntilDone("w", "x", ok, Limits{Poll: time.Second, Within: -time.Minute}) },
		"no check":        func() { WaitUntilDone("w", "x", nil, Limits{Poll: time.Second, Within: time.Minute}) },
		"two-line checks": func() { WaitUntilDone("w", "a\nb", ok, Limits{Poll: time.Second, Within: time.Minute}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			build()
		}()
	}
}

// A runner that cannot see the wait through a wrapper fails the step instead of skipping it.
func TestWaitUntilDoneHiddenFailsInsteadOfBeingSkipped(t *testing.T) {
	s := WaitUntilDone("w", "x", func(context.Context, *Env) (bool, error) { return false, nil }, Limits{Poll: time.Second, Within: time.Minute})
	if err := s.(*wrapped).Step.Apply(t.Context(), &Env{}); err == nil {
		t.Error("Apply returned nil")
	}
}
