package engine

import (
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/store"
)

// keptStep is a step of a run that a revert undoes, or of the revert.
type keptStep struct {
	name    string
	apply   func(env *Env) error
	applies int
	done    bool
}

func (s *keptStep) Name() string                              { return s.name }
func (s *keptStep) Check(context.Context, *Env) (bool, error) { return s.done, nil }
func (s *keptStep) Apply(_ context.Context, env *Env) error {
	s.applies++
	if s.apply != nil {
		if err := s.apply(env); err != nil {
			return err
		}
	}
	s.done = true
	return nil
}

// failedRun is a run that completed a step with an output, made a credential
// that couldn't be revoked, and then failed.
func failedRun(t *testing.T, v *vault) (*parkRig, state) {
	t.Helper()
	boom := errors.New("boom")
	v.revokeErr = errors.New("vault is down")
	set := &keptStep{name: "make", apply: func(env *Env) error { env.SetOutput("id", "i-123"); return nil }}
	last := &keptStep{name: "last", apply: func(*Env) error { return boom }}
	p := newParkRig(t, set, &credStep{name: "connect", v: v, path: "database/creds/app"}, last)
	r := &Runner{Steps: p.steps, StatePath: p.state, AuditPath: p.audit, RevokeCredential: v.revoke}
	if err := r.Run(t.Context(), &Env{Out: io.Discard}); !errors.Is(err, boom) {
		t.Fatalf("run: %v", err)
	}
	st := loadKept(t, p)
	if len(st.Completed) != 2 || st.Outputs["make"]["id"] != "i-123" || len(st.Credentials) != 1 {
		t.Fatalf("the failed run's state: %+v", st)
	}
	last.apply = nil
	return p, st
}

func loadKept(t *testing.T, p *parkRig) state {
	t.Helper()
	st, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func sameRun(a, b state) bool {
	return a.RunID == b.RunID && slices.Equal(a.Completed, b.Completed) && maps.EqualFunc(a.Outputs, b.Outputs, maps.Equal) && slices.Equal(a.Credentials, b.Credentials)
}

func manual(name string) *Manual { return &Manual{StepName: name, Instruction: "do " + name} }

// A revert that stops at a question leaves the failed run as it was, with its
// steps, outputs and credential notes, to be resumed.
func TestARevertStoppedAtAQuestionKeepsTheFailedRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first Step
		in    io.Reader
		want  error
	}{
		{"gate answered no", &Gate{StepName: "target prod"}, strings.NewReader("no\n"), ErrRefused},
		{"gate not answered", &Gate{StepName: "target prod"}, strings.NewReader(""), nil},
		{"gate with no terminal", &Gate{StepName: "target prod"}, nil, ErrNeedsPerson},
		{"manual undo answered no", manual("undo by hand"), strings.NewReader("no\n"), ErrRefused},
		{"manual undo with no terminal", manual("undo by hand"), nil, ErrNeedsPerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &vault{}
			p, before := failedRun(t, v)
			undo := &keptStep{name: "undo"}
			r := &Runner{Steps: []Step{tc.first, undo}, StatePath: p.state, AuditPath: p.audit, Reverts: before.RunID, RevokeCredential: v.revoke}
			err := r.Run(t.Context(), &Env{Out: io.Discard, In: tc.in})
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || undo.applies != 0 {
				t.Fatalf("revert: %v, %d undos", err, undo.applies)
			}
			if after := loadKept(t, p); !sameRun(before, after) {
				t.Fatalf("the failed run's state changed:\n%+v\n%+v", before, after)
			}
			v.revokeErr = nil
			r = &Runner{Steps: p.steps, StatePath: p.state, AuditPath: p.audit, Resume: true, RevokeCredential: v.revoke}
			if err := r.Run(t.Context(), &Env{Out: io.Discard}); err != nil {
				t.Fatalf("resume: %v", err)
			}
			if made := p.steps[0].(*keptStep).applies; made != 1 || len(v.revoked) == 0 {
				t.Errorf("make ran %d times; revoked %q", made, v.revoked)
			}
		})
	}
}

// Once a person says a manual undo is done, the run's state is the revert's,
// also when the next question is answered no: a resume of the run would skip
// the step that was undone.
func TestAManualUndoAnsweredYesReplacesTheState(t *testing.T) {
	found := manual("first by hand")
	found.Done = func(context.Context, *Env) (bool, error) { return true, nil }
	for _, parked := range []bool{false, true} {
		for name, first := range map[string]Step{"answered": manual("first by hand"), "found done": found} {
			var p *parkRig
			var before state
			if parked {
				p = newParkRig(t, &keptStep{name: "make"}, WaitFor("soak", time.Hour))
				if err := p.run(false, nil); !errors.Is(err, ErrParked) {
					t.Fatal(err)
				}
				before = loadKept(t, p)
			} else {
				p, before = failedRun(t, &vault{})
			}
			ended := false
			r := &Runner{Steps: []Step{first, manual("second by hand")}, StatePath: p.state, AuditPath: p.audit, Reverts: before.RunID,
				RevokeCredential: (&vault{}).revoke, ParkEnded: func(Abandoned) { ended = true }, now: func() time.Time { return p.clock }}
			in := "yes\nno\n"
			if name == "found done" {
				in = "no\n"
			}
			if err := r.Run(t.Context(), &Env{Out: io.Discard, In: strings.NewReader(in)}); !errors.Is(err, ErrRefused) {
				t.Fatalf("parked %v, %s: %v", parked, name, err)
			}
			after := loadKept(t, p)
			if after.RunID == before.RunID || after.Parked != nil || !slices.Equal(after.Completed, []string{"first by hand"}) || ended != parked {
				t.Errorf("parked %v, %s: run %s (was %s), parked %v, completed %q, park ended %v", parked, name, after.RunID, before.RunID, after.Parked != nil, after.Completed, ended)
			}
		}
	}
}

var errDiskFull = errors.New("the disk is full")

// savingDir records every state saved, and fails the saves fail names.
type savingDir struct {
	store.Dir
	saved []state
	fail  func(state) bool
}

type savingLease struct {
	store.Lease
	d *savingDir
}

func (d *savingDir) Lock(ctx context.Context) (store.Lease, error) {
	l, err := d.Dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	return savingLease{l, d}, nil
}

func (l savingLease) SaveState(ctx context.Context, data []byte) error {
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return err
	}
	st.Outputs, _ = loadOutputs(st.Saved)
	if l.d.fail != nil && l.d.fail(st) {
		return errDiskFull
	}
	l.d.saved = append(l.d.saved, st)
	return l.Lease.SaveState(ctx, data)
}

// Between the question and the first undo the state is the failed run's or the
// revert's: the revert's is kept before the undo runs, and when it can't be,
// nothing is undone.
func TestARevertKeepsOneStateOrTheOther(t *testing.T) {
	for _, fails := range []bool{false, true} {
		v := &vault{}
		p, before := failedRun(t, v)
		dir := &savingDir{Dir: store.Files(p.state, p.audit)}
		if fails {
			dir.fail = func(st state) bool { return st.RunID != before.RunID }
		}
		undo := &keptStep{name: "undo"}
		var atApply string
		undo.apply = func(*Env) error { atApply = loadKept(t, p).RunID; return nil }
		r := &Runner{Steps: []Step{&Gate{StepName: "target prod"}, undo}, Dir: dir, Reverts: before.RunID, RevokeCredential: v.revoke}
		err := r.Run(t.Context(), &Env{Out: io.Discard, In: strings.NewReader("yes\n")})
		after := loadKept(t, p)
		if fails {
			if err == nil || undo.applies != 0 || !sameRun(before, after) {
				t.Errorf("a save that fails: %v, %d undos, %+v", err, undo.applies, after)
			}
			continue
		}
		if err != nil || atApply == before.RunID || atApply != after.RunID {
			t.Fatalf("revert: %v, the state at the undo was %s, after it %s", err, atApply, after.RunID)
		}
		for i, st := range dir.saved {
			if st.RunID == before.RunID && (!slices.Equal(st.Completed, before.Completed) || !maps.EqualFunc(st.Outputs, before.Outputs, maps.Equal)) {
				t.Errorf("save %d is neither: %+v", i, st)
			}
		}
	}
}

// A parked run that a resume can't get past a question of stays parked, and is
// recorded as parked, for the next resume.
func TestAResumeStoppedAtAQuestionLeavesTheRunParked(t *testing.T) {
	before, after := &keptStep{name: "lower"}, &keptStep{name: "raise"}
	p := newParkRig(t, before, WaitFor("soak", time.Hour), after)
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	p.clock = p.clock.Add(2 * time.Hour)
	p.steps = append([]Step{&Gate{StepName: "newer changes"}}, p.steps...)
	r := &Runner{Steps: p.steps, StatePath: p.state, AuditPath: p.audit, Resume: true, AllowChanged: true, now: func() time.Time { return p.clock }}
	if err := r.Run(t.Context(), &Env{Out: io.Discard}); !errors.Is(err, ErrNeedsPerson) {
		t.Fatalf("resume: %v", err)
	}
	if st := loadKept(t, p); st.Parked == nil || after.applies != 0 {
		t.Fatalf("parked %v, %d applies", st.Parked != nil, after.applies)
	}
	if got := p.results(); got[len(got)-1] != "end parked" {
		t.Errorf("history: %q", got)
	}
	if err := r.Run(t.Context(), &Env{Out: io.Discard, Yes: true}); err != nil {
		t.Fatalf("resume that may pass: %v", err)
	}
	if st := loadKept(t, p); st.Parked != nil || after.applies != 1 || before.applies != 1 {
		t.Errorf("parked %v, lower %d, raise %d", st.Parked != nil, before.applies, after.applies)
	}
}

// A revert that undoes nothing leaves the earlier run's state, whether that run
// failed, finished or is parked; so does one that passes a step with no undo and
// stops at the question after it.
func TestARevertThatUndoesNothingKeepsTheRun(t *testing.T) {
	for _, kind := range []string{"failed", "ok", "parked"} {
		for _, asks := range []bool{false, true} {
			var p *parkRig
			var before state
			first := &keptStep{name: "first"}
			v := &vault{} // the failed run's can't be revoked, so its note stays
			switch kind {
			case "failed":
				p, before = failedRun(t, v)
			case "ok":
				p = newParkRig(t, first, &keptStep{name: "second"})
				if err := p.run(false, nil); err != nil {
					t.Fatal(err)
				}
				before = loadKept(t, p)
			case "parked":
				p = newParkRig(t, first, &keptStep{name: "second"}, WaitFor("soak", time.Hour))
				if err := p.run(false, nil); !errors.Is(err, ErrParked) {
					t.Fatal(err)
				}
				before = loadKept(t, p)
			}
			process := slices.Clone(p.steps)
			if asks {
				// The oldest step has a manual undo, asked after the others.
				process[0] = Undo(process[0], manual("take it back"))
			}
			ended := false
			r := &Runner{Steps: Revert(process, before.Completed), StatePath: p.state, AuditPath: p.audit, Reverts: before.RunID,
				RevokeCredential: v.revoke, ParkEnded: func(Abandoned) { ended = true }, now: func() time.Time { return p.clock }}
			err := r.Run(t.Context(), &Env{Out: io.Discard, In: strings.NewReader("no\n")})
			if asks != errors.Is(err, ErrRefused) || !asks && err != nil {
				t.Fatalf("%s, asks %v: %v", kind, asks, err)
			}
			after := loadKept(t, p)
			if !sameRun(before, after) || (after.Parked != nil) != (kind == "parked") || ended {
				t.Errorf("%s, asks %v: run %s (was %s), parked %v, completed %q, park ended %v", kind, asks, after.RunID, before.RunID, after.Parked != nil, after.Completed, ended)
			}
		}
	}
}

// A manual undo that is done and can't be written down fails as "record": it
// says to revert again and not to resume the run.
func TestAManualUndoThatCantBeRecorded(t *testing.T) {
	found := manual("first by hand")
	found.Done = func(context.Context, *Env) (bool, error) { return true, nil }
	for what, first := range map[string]Step{"the yes": manual("first by hand"), "it was found done, and that": found} {
		v := &vault{}
		p, before := failedRun(t, v)
		dir := &savingDir{Dir: store.Files(p.state, p.audit), fail: func(st state) bool { return st.RunID != before.RunID }}
		r := &Runner{Steps: []Step{first}, Dir: dir, Reverts: before.RunID, RevokeCredential: v.revoke}
		err := r.Run(t.Context(), &Env{Out: io.Discard, In: strings.NewReader("yes\n")})
		se, ok := errors.AsType[*StepError](err)
		if !ok || se.Phase != "record" || se.Step != "first by hand" {
			t.Fatalf("%s: %v", what, err)
		}
		for _, want := range []string{`"first by hand"`, what + " was not recorded (", "the disk is full", "revert again with --revert " + before.RunID, "don't resume that run with --resume"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: no %q in %v", what, want, err)
			}
		}
		if !errors.Is(err, errDiskFull) {
			t.Errorf("%s: the cause is lost: %v", what, err)
		}
		if after := loadKept(t, p); !sameRun(before, after) {
			t.Errorf("%s: %+v", what, after)
		}
	}
}

// A plan of a revert takes a parked run's place at once, and says the park ended.
func TestARevertPlanEndsAParkAtOnce(t *testing.T) {
	p := newParkRig(t, &keptStep{name: "make"}, WaitFor("soak", time.Hour))
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	before := loadKept(t, p)
	ended := 0
	r := &Runner{Steps: []Step{manual("by hand")}, StatePath: p.state, AuditPath: p.audit, Reverts: before.RunID, Plan: &PlanRef{},
		ParkEnded: func(Abandoned) { ended++ }, now: func() time.Time { return p.clock }}
	if err := r.Run(t.Context(), &Env{Out: io.Discard, In: strings.NewReader("no\n")}); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	if after := loadKept(t, p); after.RunID == before.RunID || after.Parked != nil || ended != 1 {
		t.Errorf("run %s (was %s), parked %v, park ended %d times", after.RunID, before.RunID, after.Parked != nil, ended)
	}
}
