package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/store"
)

// stoppedAtB runs a, b, c until b fails, and returns the options a resume uses.
func stoppedAtB(t *testing.T) (a, b, c *fakeStep, opts Options) {
	t.Helper()
	dir := t.TempDir()
	a, b, c = &fakeStep{name: "a"}, &fakeStep{name: "b", applyErr: errors.New("boom")}, &fakeStep{name: "c"}
	opts = Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl")}
	if err := (&Runner{Steps: steps(a, b, c), Options: opts}).Run(t.Context(), &Env{}); err == nil {
		t.Fatal("first run: want an error")
	}
	opts.Resume = true
	return a, b, c, opts
}

// A step marked done is not checked or applied: the run goes on from the next one, and the audit says who
// marked it and why, as a line of its own kind.
func TestMarkDoneContinuesAtTheNextStep(t *testing.T) {
	a, b, c, opts := stoppedAtB(t)
	opts.MarkDone, opts.Reason = "b", "fixed in the console, CHG-1"
	checks := b.checks
	var out bytes.Buffer
	if err := (&Runner{Steps: steps(a, b, c), Options: opts}).Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if b.applies != 1 || b.checks != checks {
		t.Errorf("b was checked or applied by the resume: checks %d (was %d), applies %d", b.checks, checks, b.applies)
	}
	if c.applies != 1 {
		t.Errorf("c applies = %d, want 1: the run goes on at the step after", c.applies)
	}
	recs := readAudit(t, opts.AuditPath)
	if want := []Result{Applied, Failed, Resumed, MarkedDone, Applied}; !slices.Equal(results(recs), want) {
		t.Fatalf("audit = %v, want %v", results(recs), want)
	}
	if m := recs[3]; m.Step != "b" || m.MarkedBy != Operator() || m.Reason != "fixed in the console, CHG-1" || m.Time.IsZero() {
		t.Errorf("the marked line: %+v", m)
	}
	if !strings.Contains(out.String(), "marked-done b (by hand, by "+Operator()+": fixed in the console, CHG-1)") {
		t.Errorf("output:\n%s", out.String())
	}
	st, err := loadState(t.Context(), store.Files(opts.StatePath, ""))
	if err != nil || !slices.Equal(st.Completed, []string{"a", "b", "c"}) {
		t.Errorf("state %+v, %v", st, err)
	}
}

// Without the mark, the same resume applies the failed step again: the mark is what changes it.
func TestResumeWithoutAMarkAppliesTheStepAgain(t *testing.T) {
	a, b, c, opts := stoppedAtB(t)
	b.applyErr = nil
	if err := (&Runner{Steps: steps(a, b, c), Options: opts}).Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if b.applies != 2 {
		t.Errorf("b applies = %d, want 2", b.applies)
	}
}

// A refused mark writes nothing: not the audit, not the state.
func TestMarkDoneRefused(t *testing.T) {
	gate := &Gate{StepName: "ok?"}
	manual := &Manual{StepName: "by hand", Instruction: "do it"}
	for name, tc := range map[string]struct {
		mark, reason string
		resume       bool
		steps        func(a, b, c *fakeStep) []Step
		want         string
	}{
		"not a resume":   {mark: "b", reason: "x", resume: false, want: "only a resume"},
		"no reason":      {mark: "b", resume: true, want: "a reason is needed"},
		"a later step":   {mark: "c", reason: "x", resume: true, want: `stopped at step "b"`},
		"a done step":    {mark: "a", reason: "x", resume: true, want: `stopped at step "b"`},
		"an unknown one": {mark: "nope", reason: "x", resume: true, want: `stopped at step "b"`},
		"a gate": {mark: "ok?", reason: "x", resume: true, want: "a gate",
			steps: func(a, b, c *fakeStep) []Step { return []Step{a, gate, c} }},
		"a manual step": {mark: "by hand", reason: "x", resume: true, want: "a manual step",
			steps: func(a, b, c *fakeStep) []Step { return []Step{a, manual, c} }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			a, b, c := &fakeStep{name: "a"}, &fakeStep{name: "b", applyErr: errors.New("boom")}, &fakeStep{name: "c"}
			opts := Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl")}
			list := func() []Step {
				if tc.steps != nil {
					return tc.steps(a, b, c)
				}
				return steps(a, b, c)
			}
			// The first run stops at the step under test: a gate or a manual step by a refusal.
			first := &Runner{Steps: list(), Options: opts}
			if err := first.Run(t.Context(), &Env{In: strings.NewReader("no\n")}); err == nil {
				t.Fatal("first run: want an error")
			}
			stateBefore, _ := os.ReadFile(opts.StatePath)
			auditBefore, _ := os.ReadFile(opts.AuditPath)
			opts.Resume, opts.MarkDone, opts.Reason = tc.resume, tc.mark, tc.reason
			err := (&Runner{Steps: list(), Options: opts}).Run(t.Context(), &Env{})
			var me *MarkDoneError
			if !errors.As(err, &me) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want a MarkDoneError saying %q", err, tc.want)
			}
			stateAfter, _ := os.ReadFile(opts.StatePath)
			auditAfter, _ := os.ReadFile(opts.AuditPath)
			if !bytes.Equal(stateBefore, stateAfter) || !bytes.Equal(auditBefore, auditAfter) {
				t.Errorf("a refused mark wrote: state %s -> %s, audit lines %d -> %d", stateBefore, stateAfter, bytes.Count(auditBefore, []byte("\n")), bytes.Count(auditAfter, []byte("\n")))
			}
			if c.applies != 0 {
				t.Error("the run went on after a refused mark")
			}
		})
	}
}

// A parked run waits for its time: marking its step done would skip a wait someone chose.
func TestMarkDoneRefusedForAParkedRun(t *testing.T) {
	p := newParkRig(t, &mark{name: "before"}, WaitFor("soak", time.Hour), &mark{name: "after"})
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	p.clock = p.clock.Add(2 * time.Hour) // due: the plain resume would go on
	r := &Runner{Steps: p.steps, Options: Options{StatePath: p.state, AuditPath: p.audit, Resume: true, MarkDone: "soak", Reason: "x"}, now: func() time.Time { return p.clock }}
	err := r.Run(t.Context(), &Env{})
	if me, ok := errors.AsType[*MarkDoneError](err); !ok || !strings.Contains(me.Why, "parked") {
		t.Fatalf("error %v, want a refusal that says the run is parked", err)
	}
}

// A revert's steps are the tool's own to run.
func TestMarkDoneRefusedForARevert(t *testing.T) {
	dir := t.TempDir()
	b := &fakeStep{name: "b", applyErr: errors.New("boom")}
	opts := Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl"), Reverts: "run-1"}
	if err := (&Runner{Steps: steps(b), Options: opts}).Run(t.Context(), &Env{}); err == nil {
		t.Fatal("first run: want an error")
	}
	opts.Resume, opts.MarkDone, opts.Reason = true, "b", "x"
	err := (&Runner{Steps: steps(b), Options: opts}).Run(t.Context(), &Env{})
	if me, ok := errors.AsType[*MarkDoneError](err); !ok || !strings.Contains(me.Why, "revert") {
		t.Fatalf("error %v, want a refusal that says the run is a revert", err)
	}
}

// A dry run says what the mark would do and writes nothing.
func TestMarkDoneDryRun(t *testing.T) {
	a, b, c, opts := stoppedAtB(t)
	opts.MarkDone, opts.Reason = "b", "x"
	auditBefore, _ := os.ReadFile(opts.AuditPath)
	stateBefore, _ := os.ReadFile(opts.StatePath)
	var out bytes.Buffer
	if err := (&Runner{Steps: steps(a, b, c), Options: opts}).Run(t.Context(), &Env{Out: &out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if want := "resumed     a\nmarked-done b (by hand, by " + Operator() + ": x)\nwould-apply c\n"; out.String() != want {
		t.Errorf("dry run:\n%s\nwant:\n%s", out.String(), want)
	}
	auditAfter, _ := os.ReadFile(opts.AuditPath)
	stateAfter, _ := os.ReadFile(opts.StatePath)
	if !bytes.Equal(auditBefore, auditAfter) || !bytes.Equal(stateBefore, stateAfter) {
		t.Error("a dry run wrote")
	}
}

type readsOutput struct {
	name, step, key string
	got             error
}

func (r *readsOutput) Name() string { return r.name }
func (r *readsOutput) Check(context.Context, *Env) (bool, error) {
	return false, nil
}
func (r *readsOutput) Apply(_ context.Context, env *Env) error {
	_, r.got = env.Output(r.step, r.key)
	return r.got
}

// A marked step sets no output: a step that reads one fails, and says why.
func TestMarkDoneSetsNoOutput(t *testing.T) {
	a, b, _, opts := stoppedAtB(t)
	reader := &readsOutput{name: "c", step: "b", key: "id"}
	opts.MarkDone, opts.Reason = "b", "x"
	err := (&Runner{Steps: []Step{a, b, reader}, Options: opts}).Run(t.Context(), &Env{})
	if !errors.Is(err, ErrNoOutput) || !strings.Contains(err.Error(), "marked done by hand") {
		t.Fatalf("error %v, want ErrNoOutput that says the step was marked done by hand", err)
	}
}

// What a run changed doesn't include a step marked done by hand, which is not failed any more either: a revert
// has nothing to undo there, and says so.
func TestChangesOfAMarkedStep(t *testing.T) {
	a, b, c, opts := stoppedAtB(t)
	opts.MarkDone, opts.Reason = "b", "x"
	if err := (&Runner{Steps: steps(a, b, c), Options: opts}).Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	recs := readAuditAll(t, opts.AuditPath)
	ch, err := changesOf(t, opts.AuditPath, recs[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ch.Changed, []string{"a", "c"}) || !slices.Equal(ch.MarkedDone, []string{"b"}) || len(ch.Failed) != 0 {
		t.Errorf("changes = %+v", ch)
	}
}
