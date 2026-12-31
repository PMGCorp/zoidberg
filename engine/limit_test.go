package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// flaky answers each call of Check and Apply from its lists, in order; past
// the end of a list it repeats the list's last answer.
type flaky struct {
	name    string
	checks  []checkAnswer
	applies []error
	// applyDoes makes a failed Apply make its change anyway: later checks
	// say done.
	applyDoes bool
	nChecks   int
	nApplies  int
	changed   bool
}

type checkAnswer struct {
	done bool
	err  error
}

func (f *flaky) Name() string { return f.name }

func (f *flaky) Check(context.Context, *Env) (bool, error) {
	a := f.checks[min(f.nChecks, len(f.checks)-1)]
	f.nChecks++
	return a.done || f.changed, a.err
}

func (f *flaky) Apply(context.Context, *Env) error {
	err := f.applies[min(f.nApplies, len(f.applies)-1)]
	f.nApplies++
	if err == nil || f.applyDoes {
		f.changed = true
	}
	return err
}

var errBlip = errors.New("connection reset")

func runLimited(t *testing.T, s Step) ([]auditRecord, error) {
	t.Helper()
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	r := &Runner{Steps: []Step{s}, Options: Options{AuditPath: audit}}
	err := r.Run(t.Context(), &Env{})
	return readAudit(t, audit), err
}

// attempts lists each audit line's result and attempt, such as "retrying 1".
func attempts(recs []auditRecord) []string {
	var out []string
	for _, r := range recs {
		out = append(out, string(r.Result)+" "+strconv.Itoa(r.Attempt))
	}
	return out
}

func TestRetrySucceedsOnSecondAttempt(t *testing.T) {
	f := &flaky{name: "deploy", checks: []checkAnswer{{}}, applies: []error{errBlip, nil}}
	recs, err := runLimited(t, Limit(f, Limits{Attempts: 3, Wait: 10 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := attempts(recs), []string{"retrying 1", "applied 2"}; !slices.Equal(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	if recs[0].Error != "connection reset" {
		t.Errorf("retrying line error = %q", recs[0].Error)
	}
	if f.nChecks != 3 || f.nApplies != 2 { // the check after the second apply
		t.Errorf("checks %d, applies %d; want 3 and 2", f.nChecks, f.nApplies)
	}
}

// An Apply that failed but made its change isn't repeated: the check
// before the retry finds the step done, and it counts as applied.
func TestRetryRechecksBeforeApplyingAgain(t *testing.T) {
	f := &flaky{name: "create-db", checks: []checkAnswer{{}}, applies: []error{errBlip}, applyDoes: true}
	recs, err := runLimited(t, Limit(f, Limits{Attempts: 3, Wait: 10 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := attempts(recs), []string{"retrying 1", "applied 2"}; !slices.Equal(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	if f.nApplies != 1 {
		t.Errorf("Apply ran %d times; the re-check said done, so once", f.nApplies)
	}
}

func TestRetryAttemptsExhausted(t *testing.T) {
	f := &flaky{name: "deploy", checks: []checkAnswer{{}}, applies: []error{errBlip}}
	recs, err := runLimited(t, Limit(f, Limits{Attempts: 3, Wait: time.Millisecond}))
	stepErr, ok := errors.AsType[*StepError](err)
	if !ok || stepErr.Phase != "apply" || !errors.Is(err, errBlip) {
		t.Fatalf("err = %v, want the apply's error from the last attempt", err)
	}
	if got, want := attempts(recs), []string{"retrying 1", "retrying 2", "failed 3"}; !slices.Equal(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	if f.nApplies != 3 {
		t.Errorf("Apply ran %d times, want 3", f.nApplies)
	}
}

// A check that fails is tried again too; one that then says done is a skip,
// since no Apply ran.
func TestRetryCheck(t *testing.T) {
	f := &flaky{name: "probe", checks: []checkAnswer{{err: errBlip}, {done: true}}, applies: []error{nil}}
	recs, err := runLimited(t, Limit(f, Limits{Attempts: 2}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := attempts(recs), []string{"retrying 1", "skipped 2"}; !slices.Equal(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	if f.nApplies != 0 {
		t.Errorf("Apply ran %d times, want 0", f.nApplies)
	}
}

// waits blocks Apply until its context ends, like a hung command.
type waits struct{ fakeStep }

func (w *waits) Apply(ctx context.Context, _ *Env) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestTimeout(t *testing.T) {
	s := Limit(&waits{fakeStep{name: "hang"}}, Limits{Timeout: 50 * time.Millisecond})
	start := time.Now()
	recs, err := runLimited(t, s)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("run took %v", elapsed)
	}
	timeout, ok := errors.AsType[*TimeoutError](err)
	if !ok || timeout.After != 50*time.Millisecond || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a *TimeoutError", err)
	}
	if got, want := err.Error(), `step "hang": apply: timed out after 50ms`; got != want {
		t.Errorf("err = %q, want %q", got, want)
	}
	if got, want := results(recs), []Result{Failed}; !slices.Equal(got, want) || recs[0].Error != "timed out after 50ms" {
		t.Errorf("audit = %v (%q)", got, recs[0].Error)
	}
}

// A run cancelled during a step that has a timeout fails with the
// cancellation, not a timeout.
func TestTimeoutNotBlamedForCancel(t *testing.T) {
	s := Limit(&waits{fakeStep{name: "hang"}}, Limits{Timeout: time.Hour})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := (&Runner{Steps: []Step{s}}).Run(ctx, &Env{})
	if _, ok := errors.AsType[*TimeoutError](err); ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the run's own context error", err)
	}
}

type stopSignal struct{}

func (stopSignal) Error() string { return "interrupt" }

// Ctrl-C or SIGTERM during the wait between attempts stops the run at once,
// and the step is recorded as failed.
func TestSignalDuringWait(t *testing.T) {
	f := &flaky{name: "deploy", checks: []checkAnswer{{}}, applies: []error{errBlip}}
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	ctx, cancel := context.WithCancelCause(t.Context())
	r := &Runner{Steps: []Step{Limit(f, Limits{Attempts: 3, Wait: time.Hour})}, Options: Options{AuditPath: audit}}
	env := &Env{Events: func(e Event) {
		if e.Result == Retrying {
			cancel(stopSignal{})
		}
	}}
	start := time.Now()
	err := r.Run(ctx, env)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("run took %v after the signal", elapsed)
	}
	if !errors.Is(err, stopSignal{}) || !strings.Contains(err.Error(), "stopped before attempt 2: interrupt") {
		t.Errorf("err = %v", err)
	}
	recs := readAudit(t, audit)
	if got, want := attempts(recs), []string{"retrying 1", "failed 1"}; !slices.Equal(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	if f.nApplies != 1 {
		t.Errorf("Apply ran %d times, want 1", f.nApplies)
	}
}

// A dry run tries once and doesn't wait.
func TestDryRunTriesOnce(t *testing.T) {
	f := &flaky{name: "probe", checks: []checkAnswer{{err: errBlip}}, applies: []error{nil}}
	r := &Runner{Steps: []Step{Limit(f, Limits{Attempts: 3, Wait: time.Hour})}}
	start := time.Now()
	err := r.Run(t.Context(), &Env{DryRun: true})
	if !errors.Is(err, errBlip) || time.Since(start) > 2*time.Second || f.nChecks != 1 {
		t.Errorf("err = %v after %v and %d checks; want the check's error at once", err, time.Since(start), f.nChecks)
	}
}

func TestRetryEventsAndText(t *testing.T) {
	f := &flaky{name: "deploy", checks: []checkAnswer{{}}, applies: []error{errBlip, nil}}
	var events []Event
	r := &Runner{Steps: []Step{Limit(f, Limits{Attempts: 2, Wait: 10 * time.Millisecond})}}
	if err := r.Run(t.Context(), &Env{Events: func(e Event) { events = append(events, e) }}); err != nil {
		t.Fatal(err)
	}
	var steps []Event
	for _, e := range events {
		if e.Event == "step" {
			steps = append(steps, e)
		}
	}
	want := []Event{
		{V: EventVersion, Event: "step", Step: "deploy", Result: Retrying, Attempt: 1, Error: "connection reset", Wait: "10ms"},
		{V: EventVersion, Event: "step", Step: "deploy", Result: Applied, Attempt: 2},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("step events = %+v, want %+v", steps, want)
	}

	var out bytes.Buffer
	for _, e := range want {
		writeText(&out, e)
	}
	if got, want := out.String(), "retrying    deploy (attempt 1 failed: connection reset; next in 10ms)\napplied     deploy (attempt 2)\n"; got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

func TestLimitRefusesQuestions(t *testing.T) {
	for _, s := range []Step{&Manual{StepName: "unplug"}, &Gate{StepName: "go"}} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), "answered by a person") {
					t.Errorf("Limit(%s) recovered %v, want a panic", s.Name(), r)
				}
			}()
			Limit(s, Limits{Timeout: time.Minute})
		}()
	}
}

func TestLimits(t *testing.T) {
	f := &fakeStep{name: "x"}
	s := Limit(Limit(f, Limits{Attempts: 5}), Limits{Timeout: time.Minute})
	if got := LimitsOf(s); got != (Limits{Timeout: time.Minute}) {
		t.Errorf("Limit twice: limits %+v, want the second's", got)
	}
	if s.(*wrapped).Step != Step(f) {
		t.Error("Limit twice wrapped the wrapper")
	}
	if got := LimitsOf(f); got != (Limits{}) {
		t.Errorf("LimitsOf an unlimited step = %+v", got)
	}
	for _, c := range []struct {
		l    Limits
		want string
	}{
		{Limits{}, ""},
		{Limits{Timeout: 5 * time.Minute}, "times out after 5m"},
		{Limits{Timeout: 90 * time.Minute, Attempts: 2, Wait: 30 * time.Second}, "times out after 1h30m; tried up to 2 times, 30s apart"},
		{Limits{Attempts: 3, Wait: 2 * time.Hour}, "tried up to 3 times, 2h apart, doubling"},
		{Limits{Attempts: 3}, "tried up to 3 times"},
		{Limits{Attempts: 1, Timeout: 1500 * time.Millisecond}, "times out after 1.5s"},
	} {
		if got := c.l.String(); got != c.want {
			t.Errorf("%+v.String() = %q, want %q", c.l, got, c.want)
		}
	}
}

// An error marked with NoRetry stops the attempts at once, from Apply or
// from Check, and keeps its message and what it wraps.
func TestNoRetry(t *testing.T) {
	inner := errors.New("made the change, then the response was no use")
	for _, phase := range []string{"apply", "check"} {
		f := &fakeStep{name: "x"}
		if phase == "apply" {
			f.applyErr = NoRetry(fmt.Errorf("wrapped: %w", inner))
		} else {
			f.checkErr = NoRetry(fmt.Errorf("wrapped: %w", inner))
		}
		var out strings.Builder
		err := (&Runner{Steps: []Step{Limit(f, Limits{Attempts: 3, Wait: time.Millisecond})}}).Run(t.Context(), &Env{Out: &out})
		if !errors.Is(err, inner) || !strings.Contains(err.Error(), "wrapped: made the change") {
			t.Errorf("%s: err = %v", phase, err)
		}
		if f.checks != 1 || f.applies != map[string]int{"apply": 1, "check": 0}[phase] || strings.Contains(out.String(), "retrying") {
			t.Errorf("%s: %d checks, %d applies, output %q", phase, f.checks, f.applies, out.String())
		}
	}
	if NoRetry(nil) != nil {
		t.Error("NoRetry(nil) isn't nil")
	}
	if got := NoRetry(inner).Error(); got != inner.Error() {
		t.Errorf("message %q", got)
	}
}

// hangs is a step whose Check or Apply, as phase says, runs until its time is
// over and then returns the context's error, marked with NoRetry or not.
type hangs struct {
	fakeStep
	phase  string
	marked bool
}

func (h *hangs) wait(ctx context.Context, phase string) error {
	if h.phase != phase {
		return nil
	}
	<-ctx.Done()
	if h.marked {
		return NoRetry(ctx.Err())
	}
	return ctx.Err()
}

func (h *hangs) Check(ctx context.Context, _ *Env) (bool, error) {
	h.checks++
	return false, h.wait(ctx, "check")
}

func (h *hangs) Apply(ctx context.Context, _ *Env) error {
	h.applies++
	return h.wait(ctx, "apply")
}

// A call that ran out of time keeps its NoRetry mark: a marked one isn't tried
// again, an unmarked one is, and both are a *TimeoutError.
func TestNoRetryOnATimeout(t *testing.T) {
	for _, phase := range []string{"apply", "check"} {
		for _, marked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/marked=%v", phase, marked), func(t *testing.T) {
				h := &hangs{name: "x", phase: phase, marked: marked}
				s := Limit(h, Limits{Timeout: 20 * time.Millisecond, Attempts: 3, Wait: time.Millisecond})
				err := (&Runner{Steps: []Step{s}}).Run(t.Context(), &Env{})
				if _, ok := errors.AsType[*TimeoutError](err); !ok || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("err = %v, want a *TimeoutError", err)
				}
				if got, want := err.Error(), `step "x": `+phase+`: timed out after 20ms`; got != want {
					t.Errorf("err = %q, want %q", got, want)
				}
				calls, want := h.checks, 3
				if phase == "apply" {
					calls = h.applies
				}
				if marked {
					want = 1
				}
				if calls != want {
					t.Errorf("%s was called %d times, want %d", phase, calls, want)
				}
			})
		}
	}
}

// madeByCheck is a step whose Check is its change.
type madeByCheck struct{ *flaky }

func (madeByCheck) Lint() []Finding { return []Finding{{Rule: RuleCheckIsApply}} }

// A failed line has not_applied only when this invocation changed nothing for
// the step: no Apply was called, and its Check isn't its change. A revert reads
// it from then on, so every place that writes the line is here.
func TestNotAppliedOnAFailedLine(t *testing.T) {
	applyFails := func() *flaky { return &flaky{name: "a", checks: []checkAnswer{{}}, applies: []error{errBlip}} }
	checkFails := func() *flaky { return &flaky{name: "a", checks: []checkAnswer{{err: errBlip}}} }
	applyThenCheckFails := &flaky{name: "a", checks: []checkAnswer{{}, {err: errBlip}}, applies: []error{errBlip}}
	twice := Limits{Attempts: 2, Wait: time.Millisecond}
	long := Limits{Attempts: 2, Wait: time.Hour}
	for _, tt := range []struct {
		name string
		step Step
		in   io.Reader
		stop bool // the run is stopped in the wait before the next attempt
		want bool
	}{
		{"check fails", checkFails(), nil, false, true},
		{"apply fails", applyFails(), nil, false, false},
		{"apply fails, then the check", Limit(applyThenCheckFails, twice), nil, false, false},
		{"stopped waiting after a failed check", Limit(checkFails(), long), nil, true, true},
		{"stopped waiting after a failed apply", Limit(applyFails(), long), nil, true, false},
		{"its check is its apply", madeByCheck{checkFails()}, nil, false, false},
		{"its check is its apply, stopped waiting", Limit(madeByCheck{checkFails()}, long), nil, true, false},
		{"gate that can't ask", &Gate{StepName: "a"}, nil, false, true},
		{"gate stopped while it asks", &Gate{StepName: "a"}, strings.NewReader(""), false, true},
		{"manual step that can't ask", &Manual{StepName: "a", Instruction: "do it"}, nil, false, true},
		{"manual step stopped while it asks", &Manual{StepName: "a", Instruction: "do it"}, strings.NewReader(""), false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			env := &Env{In: tt.in}
			env.Observe = func(e Event) {
				if tt.stop && e.Result == Retrying {
					cancel()
				}
			}
			r := runner(t, tt.step)
			if err := r.Run(ctx, env); err == nil {
				t.Fatal("the run succeeded")
			}
			recs := readAudit(t, r.AuditPath)
			if last := recs[len(recs)-1]; last.Result != Failed || last.NotApplied != tt.want {
				t.Errorf("the line is %s, not_applied %v; want failed and %v", last.Result, last.NotApplied, tt.want)
			}
		})
	}
}
