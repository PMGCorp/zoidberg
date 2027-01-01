package cli

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

// onText calls then, once, as soon as text has been written to it.
type onText struct {
	buf  bytes.Buffer
	text string
	then func()
}

func (w *onText) Write(p []byte) (int, error) {
	w.buf.Write(p)
	if then := w.then; then != nil && strings.Contains(w.buf.String(), w.text) {
		w.then = nil
		then()
	}
	return len(p), nil
}

// runUntil runs args, calling then when text first shows, on stdout or stderr:
// that forces what then does to happen between two points of the command.
func (c *revCtx) runUntil(text string, then func(), args ...string) (string, error) {
	c.t.Helper()
	root := New("tool", c.tool.systems()...)
	w := &onText{text: text, then: then}
	root.SetOut(w)
	root.SetErr(w)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(append([]string{"--state-dir", c.state, "--config", c.cfg}, args...))
	err := root.ExecuteContext(c.t.Context())
	if w.then != nil {
		c.t.Fatalf("%q was never written:\n%s", text, w.buf.String())
	}
	return w.buf.String(), err
}

// paused starts a run on prod and holds it while it applies step b. It gives
// the run's ID, and what lets the run go on and waits for it to end.
func (c *revCtx) paused() (id string, finish func()) {
	c.t.Helper()
	root := New("tool", c.tool.systems()...)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--state-dir", c.state, "--config", c.cfg, "--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--output", "json"})
	reached, release, done := make(chan string, 1), make(chan struct{}), make(chan error, 1)
	c.tool.b.onApply = func() {
		c.tool.b.onApply = nil
		reached <- runIDOf(c.t, out.String())
		<-release
	}
	go func() { done <- root.ExecuteContext(c.t.Context()) }()
	select {
	case id = <-reached:
	case err := <-done:
		c.t.Fatalf("the run ended before step b: %v", err)
	}
	return id, func() {
		c.t.Helper()
		close(release)
		if err := <-done; err != nil {
			c.t.Fatal(err)
		}
	}
}

func (c *revCtx) undone() int { return c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies }

const cantResume = "can't be resumed afterwards"

// The run goes on and ends between the revert's read of the history and its
// lock: the revert would undo only what it read, so it undoes nothing.
func TestRevertStartedAsTheRunEnds(t *testing.T) {
	c := newRevCtx(t)
	id, finish := c.paused()

	// While the run is going, a revert is refused, and says nothing about resuming.
	out, errOut, err := c.undo(id)
	wantCode(t, err, ExitLocked, "")
	if strings.Contains(out+errOut, cantResume) {
		t.Errorf("a refused revert:\n%s%s", out, errOut)
	}

	got, err := c.runUntil("undoing run ", finish,
		"--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "CHG-2 undo")
	wantCode(t, err, ExitLocked, "changed while this revert was starting, so nothing was undone; run the revert again")
	if c.undone() != 0 || strings.Contains(got, cantResume) {
		t.Errorf("undone %d steps:\n%s", c.undone(), got)
	}

	if out, errOut, err := c.undo(id); err != nil || c.undone() != 3 {
		t.Errorf("run again: err %v, undone %d\n%s%s", err, c.undone(), out, errOut)
	}
}

// Another run changes the same step between the two: the run to revert is
// that one, as it is when the revert starts after it.
func TestRevertStartedAsAnotherRunChangesTheSameStep(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	var later string
	got, err := c.runUntil("undoing run ", func() {
		c.tool.b.done = false
		later = c.ship()
	}, "--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "CHG-2 undo")
	wantCode(t, err, ExitUsage, "revert run "+short(later)+" instead")
	if c.undone() != 0 {
		t.Errorf("undone %d steps:\n%s", c.undone(), got)
	}
}

// A plan of a revert is for the steps it shows: a run that ends while it is
// applied makes it a plan for other steps.
func TestRevertPlanAppliedAsTheRunEnds(t *testing.T) {
	c := newRevCtx(t)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	file := filepath.Join(t.TempDir(), "undo.plan")
	as(t, "alice")
	id, finish := c.paused()
	c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "CHG-2 undo", "--plan", file)
	as(t, "bob")
	c.mustRun("plan", "approve", file)
	got, err := c.runUntil("undoing run ", finish, "apply", file)
	wantCode(t, err, ExitPlanRefused, "nothing was undone; make a new plan")
	if c.undone() != 0 {
		t.Errorf("undone %d steps:\n%s", c.undone(), got)
	}
}

// --undo-on-failure reads the history after the failed run has ended, so the
// same holds there.
func TestUndoOnFailureAsAnotherRunChangesTheSameStep(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	got, err := c.runUntil("undoing the steps it changed", func() {
		c.tool.c.applyErr = nil
		c.tool.a.done = false
		c.ship()
	}, "--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "couldn't undo it: run ")
	if c.undone() != 0 {
		t.Errorf("undone %d steps:\n%s", c.undone(), got)
	}
}

// A signal or a lost lock that comes while the history is read again under the
// lock ends the revert as it does a moment earlier or later, and nothing is undone.
func TestRevertStoppedWhileTheHistoryIsReadAgain(t *testing.T) {
	for _, mode := range []string{"revert", "plan", "undo-on-failure"} {
		for _, tc := range []struct {
			name   string
			signal syscall.Signal // 0 for a lost lock
			code   int
		}{
			{"SIGTERM", syscall.SIGTERM, ExitTerminated},
			{"SIGINT", syscall.SIGINT, ExitInterrupted},
			{"a lost lock", 0, ExitLocked},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				s := withSharedStore(t)
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				dir := t.TempDir()
				undo, last := &fakeStep{name: "undo-first"}, &fakeStep{name: "last"}
				if mode == "undo-on-failure" {
					last.applyErr = errors.New("boom")
				}
				tool := touchTool(Action{Name: "failover", Touches: []Touch{database}, Steps: []engine.Step{engine.Undo(&fakeStep{name: "first"}, undo), last}})
				command := func(args ...string) (string, error) {
					out, errOut, err := execute(ctx, dir, tool, strings.NewReader(""), args...)
					return out + errOut, err
				}
				must := func(args ...string) string {
					out, err := command(args...)
					if err != nil {
						t.Fatal(err, out)
					}
					return out
				}
				failover := []string{"postgres", "cluster", "failover"}
				args := append(slices.Clone(failover), "--undo-on-failure")
				locks := 2 // the run's, then its undo's
				if mode != "undo-on-failure" {
					id := runIDOf(t, must(append(slices.Clone(failover), "--output", "json")...))
					args, locks = append(slices.Clone(failover), "--revert", id), 1
					if mode == "plan" {
						file := filepath.Join(t.TempDir(), "undo.plan")
						as(t, "alice")
						must(append(slices.Clone(args), "--plan", file)...)
						as(t, "bob")
						must("plan", "approve", file)
						args = []string{"apply", file}
					}
				}

				lost, taken, stopped := make(chan struct{}), 0, false
				var locked context.Context // what the run's lock was taken under
				s.taking = func(run context.Context, key string) error {
					if strings.HasPrefix(key, "postgres/") {
						taken, locked = taken+1, run
					} else {
						s.lost[key] = lost // the lock of what the action changes
					}
					return nil
				}
				s.reading = func(run context.Context, key string) error {
					if taken != locks || stopped || !strings.HasPrefix(key, "postgres/") {
						return nil
					}
					stopped = true
					if tc.signal != 0 {
						cancel(signalError{tc.signal})
					} else {
						// A lost lock doesn't cut the read off.
						close(lost)
						<-locked.Done()
					}
					return run.Err()
				}
				out, err := command(args...)
				if !stopped || undo.applies != 0 || ExitCode(err) != tc.code {
					t.Errorf("stopped %t, undone %d, exit %d, want %d: %v\n%s", stopped, undo.applies, ExitCode(err), tc.code, err, out)
				}
				// The revert's lock is let go: the next one needs no --unlock.
				if err := s.Dir("postgres/cluster/failover").Held(t.Context()); err != nil {
					t.Error("the lock is still held:", err)
				}
			})
		}
	}
}

// A history that can't be read when the plan of a revert is applied is said to
// be that: the plan is fine, and applying it again works.
func TestAPlanIsNotBlamedForAHistoryThatCantBeRead(t *testing.T) {
	blamed := 0
	for n := 1; ; n++ {
		s := withSharedStore(t)
		undo := &fakeStep{name: "undo-first"}
		tool := touchTool(Action{Name: "failover", Steps: []engine.Step{engine.Undo(&fakeStep{name: "first"}, undo)}})
		dir := t.TempDir()
		command := func(args ...string) (string, error) {
			out, errOut, err := execute(t.Context(), dir, tool, strings.NewReader(""), args...)
			return out + errOut, err
		}
		must := func(args ...string) string {
			out, err := command(args...)
			if err != nil {
				t.Fatal(err, out)
			}
			return out
		}
		failover := []string{"postgres", "cluster", "failover"}
		id := runIDOf(t, must(append(slices.Clone(failover), "--output", "json")...))
		file := filepath.Join(t.TempDir(), "undo.plan")
		as(t, "alice")
		must(append(slices.Clone(failover), "--revert", id, "--plan", file)...)
		as(t, "bob")
		must("plan", "approve", file)

		reads := 0
		s.reading = func(context.Context, string) error {
			if reads++; reads == n {
				return errors.New("503 Service Unavailable")
			}
			return nil
		}
		out, err := command("apply", file)
		if reads < n {
			break
		}
		if err == nil {
			continue // a read that nothing depends on
		}
		blamed++
		if ExitCode(err) != ExitFailed || !strings.Contains(err.Error(), "couldn't read the history: 503") || !strings.HasSuffix(err.Error(), "; try again") || strings.Contains(err.Error(), "new plan") {
			t.Errorf("read %d: exit %d, %v\n%s", n, ExitCode(err), err, out)
		}
		s.reading = nil
		must("apply", file)
		if undo.applies != 1 {
			t.Errorf("read %d: undone %d times", n, undo.applies)
		}
	}
	if blamed < 2 {
		t.Errorf("only %d reads stopped the plan; the first and the one under the lock should", blamed)
	}
}

// --undo-on-failure finds the history changed as its undo starts, here by a
// resume of the failed run that was quicker: it says how to undo the run.
func TestUndoOnFailureAsTheRunIsResumed(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	// The note comes after the history is read and before the lock.
	got, err := c.runUntil("c failed in that run", func() {
		c.tool.c.applyErr = nil
		c.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--resume")
	}, "--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "changed while this revert was starting, so nothing was undone; undo the run with --revert ")
	if c.undone() != 0 {
		t.Errorf("undone %d steps:\n%s", c.undone(), got)
	}
}

// "can't be resumed afterwards" is said of the run whose state the revert
// replaces: not once a later run has replaced it.
func TestRevertOfARunWhoseStateIsGone(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	id := c.ship()
	c.ship() // changes nothing, and fails as the first did
	out, errOut, err := c.undo(id)
	if err != nil || c.undone() != 2 || strings.Contains(out+errOut, cantResume) {
		t.Errorf("err %v, undone %d\n%s%s", err, c.undone(), out, errOut)
	}
}

// Nor of a parked run, which stays parked.
func TestRevertOfAParkedRunSaysNothingOfResuming(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	undo := &fakeStep{name: "undo-first"}
	systems := touchTool(Action{Name: "failover", Steps: []engine.Step{
		engine.Undo(&fakeStep{name: "first"}, undo),
		engine.Limit(&fakeStep{name: "soak", noEffect: true}, engine.Limits{Poll: time.Hour, Within: 48 * time.Hour, Park: true}),
	}})
	dir := t.TempDir()
	out, err := run(t, dir, systems, "postgres", "cluster", "failover", "--output", "json")
	if ExitCode(err) != ExitParked {
		t.Fatalf("not parked: %v\n%s", err, out)
	}
	out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), "postgres", "cluster", "failover", "--revert", runIDOf(t, out))
	if err != nil || undo.applies != 1 || strings.Contains(out+errOut, cantResume) {
		t.Errorf("err %v, undone %d\n%s%s", err, undo.applies, out, errOut)
	}
}

// A revert without a plan that can't read the history fails as an apply does:
// the command line was right.
func TestARevertThatCantReadTheHistoryIsNotAWrongCommandLine(t *testing.T) {
	blamed := 0
	for n := 1; ; n++ {
		s := withSharedStore(t)
		undo := &fakeStep{name: "undo-first"}
		tool := touchTool(Action{Name: "failover", Steps: []engine.Step{engine.Undo(&fakeStep{name: "first"}, undo)}})
		dir := t.TempDir()
		command := func(args ...string) (string, error) {
			out, errOut, err := execute(t.Context(), dir, tool, strings.NewReader(""), args...)
			return out + errOut, err
		}
		failover := []string{"postgres", "cluster", "failover"}
		out, err := command(append(slices.Clone(failover), "--output", "json")...)
		if err != nil {
			t.Fatal(err, out)
		}
		id := runIDOf(t, out)

		reads := 0
		s.reading = func(context.Context, string) error {
			if reads++; reads == n {
				return errors.New("503 Service Unavailable")
			}
			return nil
		}
		out, err = command(append(slices.Clone(failover), "--revert", id)...)
		if reads < n {
			break
		}
		if err == nil || !strings.Contains(err.Error(), "couldn't read the history") {
			continue // a read that nothing depends on, or that of something else
		}
		blamed++
		if ExitCode(err) != ExitFailed {
			t.Errorf("read %d: exit %d, %v\n%s", n, ExitCode(err), err, out)
		}
	}
	if blamed < 1 {
		t.Error("no read of the history stopped the revert")
	}
}
