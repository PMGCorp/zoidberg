package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// vStep is a step whose Check answers from a list, one answer for each check
// (the last repeats), and whose Apply only counts.
type vStep struct {
	name       string
	answers    []bool
	checkErr   error // returned by every check from errAt on
	errAt      int
	noCheck    bool // says it has no check, as a ready-made step with none does
	isApply    bool // says its check is its change
	applyErr   error
	checks     int
	applies    int
	sawRecheck []bool // whether each Check ran as the one after an Apply
	onCheck    func(*Env)
}

func (s *vStep) Name() string { return s.name }

func (s *vStep) Check(ctx context.Context, env *Env) (bool, error) {
	n := s.checks
	s.checks++
	s.sawRecheck = append(s.sawRecheck, Rechecking(ctx))
	if s.onCheck != nil {
		s.onCheck(env)
	}
	if s.checkErr != nil && n >= s.errAt {
		return false, s.checkErr
	}
	return s.answers[min(n, len(s.answers)-1)], nil
}

func (s *vStep) Apply(context.Context, *Env) error {
	s.applies++
	return s.applyErr
}

func (s *vStep) Lint() []Finding {
	switch {
	case s.noCheck:
		return []Finding{{Rule: RuleNoCheck}}
	case s.isApply:
		return []Finding{{Rule: RuleCheckIsApply}}
	}
	return nil
}

// A step that applied is read back: done keeps the result applied, and the
// check ran exactly twice, the second time marked as the one after the apply.
func TestVerifyDoneAfterApplyIsApplied(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false, true}}
	r := runner(t, s)
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	wantResults(t, r, Applied)
	if s.checks != 2 || s.applies != 1 {
		t.Errorf("checks %d, applies %d; want 2 and 1", s.checks, s.applies)
	}
	if len(s.sawRecheck) != 2 || s.sawRecheck[0] || !s.sawRecheck[1] {
		t.Errorf("rechecking flags = %v; want only the second check marked", s.sawRecheck)
	}
}

// A step that applied and whose check still says not done fails, with the
// words in the error, in the audit line and in the event, and phase verify.
// A resume runs the step again.
func TestVerifyStillNotDoneFails(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false}}
	r := runner(t, s)
	var events []Event
	err := r.Run(t.Context(), &Env{Events: func(e Event) { events = append(events, e) }})
	se, ok := errors.AsType[*StepError](err)
	if !ok || se.Step != "a" || se.Phase != "verify" {
		t.Fatalf("err = %v, want a StepError for a, phase verify", err)
	}
	const words = "applied, but its check still says not done"
	if !strings.Contains(err.Error(), words) {
		t.Errorf("err = %v, want %q", err, words)
	}
	recs := wantResults(t, r, Failed)
	if recs[0].Error != words {
		t.Errorf("audit error = %q, want %q", recs[0].Error, words)
	}
	var failed Event
	for _, e := range events {
		if e.Event == "step" && e.Result == Failed {
			failed = e
		}
	}
	if failed.Error != words {
		t.Errorf("event error = %q, want %q", failed.Error, words)
	}
	if s.checks != 2 || s.applies != 1 {
		t.Errorf("checks %d, applies %d; want 2 and 1", s.checks, s.applies)
	}
	// --resume tries the step again, as after any failure.
	s.answers = []bool{false, true}
	s.checks = 0
	r.Resume = true
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if s.applies != 2 {
		t.Errorf("a resume applied %d times in all, want 2", s.applies)
	}
}

// A check that fails after the apply fails the step with its own error.
func TestVerifyCheckErrorAfterApplyFails(t *testing.T) {
	boom := errors.New("api is down")
	s := &vStep{name: "a", answers: []bool{false}, checkErr: boom, errAt: 1}
	r := runner(t, s)
	err := r.Run(t.Context(), &Env{})
	se, ok := errors.AsType[*StepError](err)
	if !ok || se.Phase != "verify" || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want phase verify wrapping the check's error", err)
	}
	if s.applies != 1 {
		t.Errorf("applies = %d", s.applies)
	}
	// The audit line says the change was sent, and keeps the cause.
	const words = "applied, but checking it again failed: api is down"
	if recs := readAudit(t, r.AuditPath); recs[len(recs)-1].Error != words {
		t.Errorf("audit error = %q, want %q", recs[len(recs)-1].Error, words)
	}
}

// A check that keeps failing in the attempts after the apply still says the
// change was made.
func TestVerifyAttemptsKeepSayingTheChangeWasMade(t *testing.T) {
	boom := errors.New("api is down")
	s := &vStep{name: "a", answers: []bool{false}, checkErr: boom, errAt: 2}
	r := runner(t, Limit(s, Limits{Attempts: 2, Wait: time.Millisecond}))
	err := r.Run(t.Context(), &Env{})
	se, ok := errors.AsType[*StepError](err)
	if !ok || se.Phase != "verify" || !errors.Is(err, boom) || s.applies != 1 {
		t.Fatalf("err = %v, applies %d; want phase verify wrapping the error, one apply", err, s.applies)
	}
	const words = "applied, but checking it again failed: api is down"
	if recs := readAudit(t, r.AuditPath); recs[len(recs)-1].Error != words {
		t.Errorf("audit error = %q, want %q", recs[len(recs)-1].Error, words)
	}
}

// After a verify that failed, the attempts of the same run only check: a
// provider slow to show the change is waited for, and never applied twice.
func TestVerifyRetriesCheckButDoNotApplyAgain(t *testing.T) {
	// check 1 (before), check 2 (after the apply), check 3 (attempt 2), check 4 (attempt 3).
	s := &vStep{name: "a", answers: []bool{false, false, false, true}}
	r := runner(t, Limit(s, Limits{Attempts: 3, Wait: time.Millisecond}))
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if s.applies != 1 || s.checks != 4 {
		t.Errorf("applies %d, checks %d; want 1 and 4", s.applies, s.checks)
	}
	recs := readAudit(t, r.AuditPath)
	if got := results(recs); len(got) != 3 || got[0] != Retrying || got[1] != Retrying || got[2] != Applied {
		t.Errorf("audit = %v, want retrying, retrying, applied (it did apply, in this run)", got)
	}
}

// When the check never says done, the attempts run out with the verify error.
func TestVerifyAttemptsRunOut(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false}}
	err := runner(t, Limit(s, Limits{Attempts: 2, Wait: time.Millisecond})).Run(t.Context(), &Env{})
	se, ok := errors.AsType[*StepError](err)
	if !ok || se.Phase != "verify" || s.applies != 1 {
		t.Fatalf("err = %v, applies %d; want phase verify and one apply", err, s.applies)
	}
}

// A step that says it has no check, or that its check is its change, is not
// read back: its check says not done by design, or would change it again.
func TestVerifyIsNotRunForAStepWithNoCheckOrACheckThatIsTheChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    *vStep
	}{
		{"no check", &vStep{name: "a", answers: []bool{false}, noCheck: true}},
		{"check is apply", &vStep{name: "a", answers: []bool{false}, isApply: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runner(t, tc.s)
			if err := r.Run(t.Context(), &Env{}); err != nil {
				t.Fatal(err)
			}
			wantResults(t, r, Applied)
			if tc.s.checks != 1 || tc.s.applies != 1 {
				t.Errorf("checks %d, applies %d; want 1 and 1", tc.s.checks, tc.s.applies)
			}
		})
	}
}

// NoVerify asks for the one check, and says so in the limits' words.
func TestVerifyNoVerify(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false}}
	r := runner(t, Limit(s, Limits{NoVerify: true}))
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	wantResults(t, r, Applied)
	if s.checks != 1 {
		t.Errorf("checks = %d, want 1", s.checks)
	}
	if got := (Limits{NoVerify: true}).String(); got != "its check is not run again after it applies" {
		t.Errorf("String = %q", got)
	}
	if got := (Limits{}).String(); strings.Contains(got, "again") {
		t.Errorf("String of no limits = %q", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("Limit accepted NoVerify with Poll")
		}
	}()
	Limit(s, Limits{NoVerify: true, Poll: time.Second, Within: time.Minute})
}

// A step that waits for its check is not read back again: it never applies.
func TestVerifyNotRunForAWaitingStepOrAQuestion(t *testing.T) {
	w := &vStep{name: "w", answers: []bool{false, false, true}}
	r := runner(t, Limit(w, Limits{Poll: time.Millisecond, Within: time.Minute}),
		&Manual{StepName: "m", Instruction: "do it"}, &Gate{StepName: "g", Summary: "go"})
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\nyes\n"), Out: &strings.Builder{}}); err != nil {
		t.Fatal(err)
	}
	if w.checks != 3 || w.applies != 0 {
		t.Errorf("waiting step: checks %d, applies %d; want 3 and 0", w.checks, w.applies)
	}
}

// A dry run applies nothing, so it reads nothing back.
func TestVerifyNotRunInADryRun(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false}}
	if err := runner(t, s).Run(t.Context(), &Env{DryRun: true, Out: &strings.Builder{}}); err != nil {
		t.Fatal(err)
	}
	if s.checks != 1 || s.applies != 0 {
		t.Errorf("checks %d, applies %d; want 1 and 0", s.checks, s.applies)
	}
}

// The check after the apply sees the same context as any check, plus the mark,
// also through the wrapper that Limit makes.
func TestVerifyMarkReachesAWrappedCheck(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false, true}}
	if err := runner(t, Limit(s, Limits{Timeout: time.Minute})).Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if len(s.sawRecheck) != 2 || s.sawRecheck[0] || !s.sawRecheck[1] {
		t.Errorf("rechecking flags = %v", s.sawRecheck)
	}
	if Rechecking(t.Context()) {
		t.Error("a plain context says it is rechecking")
	}
}

// What the check after the apply sets replaces what the apply set with the same key.
func TestVerifyOutputsOfTheCheckReplaceTheApplys(t *testing.T) {
	s := &vStep{name: "a", answers: []bool{false, true}}
	s.onCheck = func(env *Env) {
		if s.checks == 2 {
			env.SetOutput("id", "from-the-check")
		}
	}
	env := &Env{}
	r := runner(t, s)
	if err := r.Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	if got, _ := env.Output("a", "id"); got != "from-the-check" {
		t.Errorf("output = %q, want the check's", got)
	}
}

// An undo that a revert runs, and a step of a composed action, are renamed
// steps: they keep what the step's type says of its check.
func TestVerifyNamedStepsKeepTheNoCheckFinding(t *testing.T) {
	undo := &vStep{name: "undo-a", answers: []bool{false}, noCheck: true}
	a := Undo(&vStep{name: "a", answers: []bool{false, true}}, undo)
	r := runner(t, Revert([]Step{a}, []string{"a"})...)
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if undo.checks != 1 || undo.applies != 1 {
		t.Errorf("undo: checks %d, applies %d; want 1 and 1", undo.checks, undo.applies)
	}
	inner := &vStep{name: "i", answers: []bool{false}, noCheck: true}
	if err := runner(t, Scope("outer", "p", "1", nil, []Step{inner})...).Run(t.Context(), &Env{}); err != nil {
		t.Fatalf("scope: %v", err)
	}
	if inner.checks != 1 || inner.applies != 1 {
		t.Errorf("inner: checks %d, applies %d; want 1 and 1", inner.checks, inner.applies)
	}
	// And a named step with a check is read back, in a revert and in a scope.
	u2 := &vStep{name: "undo-b", answers: []bool{false}}
	b := Undo(&vStep{name: "b", answers: []bool{false, true}}, u2)
	if err := runner(t, Revert([]Step{b}, []string{"b"})...).Run(t.Context(), &Env{}); err == nil {
		t.Error("an undo whose check still says not done did not fail")
	}
	i2 := &vStep{name: "i2", answers: []bool{false}}
	if err := runner(t, Scope("outer", "p", "1", nil, []Step{i2})...).Run(t.Context(), &Env{}); err == nil {
		t.Error("a composed step whose check still says not done did not fail")
	}
}
