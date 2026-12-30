package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// sharedStore is the local store made to fail as a shared one can: a lock
// outlives a run that died and can be broken, a record can't be written, or a
// lease is lost.
type sharedStore struct {
	store.Store
	mu       sync.Mutex
	dead     map[string]store.Lease // held by runs that are gone
	unlocked []string
	failSave func(key string, data []byte) error // data is nil for a removal
	lost     map[string]chan struct{}
	// taking, when set, is asked before a lock is taken; an error from it is
	// the answer.
	taking func(ctx context.Context, key string) error
	// reading, when set, is asked before an audit log is read; an error from it
	// is the answer.
	reading func(ctx context.Context, key string) error
}

func withSharedStore(t *testing.T) *sharedStore {
	t.Helper()
	s := &sharedStore{dead: map[string]store.Lease{}, lost: map[string]chan struct{}{}}
	old := newStore
	newStore = func(base string) store.Store { s.Store = store.Local(base); return s }
	t.Cleanup(func() {
		newStore = old
		for _, l := range s.dead {
			l.Close()
		}
	})
	return s
}

func (s *sharedStore) Dir(key string) store.Dir { return sharedDir{s.Store.Dir(key), s, key} }

type sharedDir struct {
	store.Dir
	s   *sharedStore
	key string
}

func (d sharedDir) Audit() store.Audit {
	if d.s.reading == nil {
		return d.Dir.Audit()
	}
	return sharedAudit{d.Dir.Audit(), d.s, d.key}
}

type sharedAudit struct {
	store.Audit
	s   *sharedStore
	key string
}

func (a sharedAudit) Read(ctx context.Context, fn func(store.Line) bool) error {
	if err := a.s.reading(ctx, a.key); err != nil {
		return err
	}
	return a.Audit.Read(ctx, fn)
}

func (d sharedDir) Lock(ctx context.Context) (store.Lease, error) {
	if f := d.s.taking; f != nil {
		if err := f(ctx, d.key); err != nil {
			return nil, err
		}
	}
	l, err := d.Dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	return sharedLease{l, d.s, d.key}, nil
}

func (d sharedDir) Unlock(context.Context) (string, error) {
	d.s.mu.Lock()
	defer d.s.mu.Unlock()
	l, ok := d.s.dead[d.key]
	if !ok {
		return "", nil
	}
	delete(d.s.dead, d.key)
	d.s.unlocked = append(d.s.unlocked, d.key)
	return "bob@laptop", l.Close()
}

type sharedLease struct {
	store.Lease
	s   *sharedStore
	key string
}

func (l sharedLease) Lost() <-chan struct{} {
	if c, ok := l.s.lost[l.key]; ok {
		return c
	}
	return l.Lease.Lost()
}

func (l sharedLease) SaveState(ctx context.Context, data []byte) error {
	if f := l.s.failSave; f != nil {
		if err := f(l.key, data); err != nil {
			return err
		}
	}
	return l.Lease.SaveState(ctx, data)
}

func (l sharedLease) RemoveState(ctx context.Context) error {
	if f := l.s.failSave; f != nil {
		if err := f(l.key, nil); err != nil {
			return err
		}
	}
	return l.Lease.RemoveState(ctx)
}

// die leaves key locked, as a run that was killed does, with rec as its record
// when there is one.
func (s *sharedStore) die(t *testing.T, state, key string, rec *thingRecord) {
	t.Helper()
	s.Store = store.Local(state)
	l, err := s.Store.Dir(key).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rec != nil {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SaveState(t.Context(), data); err != nil {
			t.Fatal(err)
		}
	}
	s.dead[key] = l
}

const (
	failoverKey = "postgres/cluster/failover"
	databaseKey = thingsDir + "/no-target/database"
)

func holds(action, key string) *thingRecord {
	return &thingRecord{Holder: &thingUse{Action: action, Key: key, By: "bob@laptop (process 41)", Since: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), RunID: "gone"}}
}

func TestUnlockBreaksTheLocksOfTheThingsTheRunHolds(t *testing.T) {
	systems := touchTool(act("failover", &fakeStep{name: "failover"}, database), act("upgrade", &fakeStep{name: "upgrade"}, database))
	unlock := func(t *testing.T, state string) string {
		t.Helper()
		out, err := run(t, state, systems, "postgres", "cluster", "failover", "--unlock", "--reason", "the laptop is gone")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}
	history := func(t *testing.T, state string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(state, filepath.FromSlash(failoverKey), "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, tt := range []struct {
		name          string
		runLocked     bool
		rec           *thingRecord
		unlocked      []string
		says, history []string
	}{
		{"both are still held", true, holds("postgres cluster failover", failoverKey), []string{databaseKey, failoverKey},
			[]string{"it was held by bob@laptop; unlocked database too"}, []string{"broke the lock held by bob@laptop; also of database"}},
		{"the run's own lock has already ended", false, holds("postgres cluster failover", failoverKey), []string{databaseKey},
			[]string{"unlocked database: it was held by bob@laptop"}, []string{"broke the lock of database held by bob@laptop"}},
		{"another action holds the thing", true, holds("postgres cluster upgrade", "postgres/cluster/upgrade"), []string{failoverKey},
			[]string{"database was not unlocked: postgres cluster upgrade holds it", "postgres cluster upgrade --unlock --reason 'why'"},
			[]string{"broke the lock held by bob@laptop\""}},
		{"a holder that has not said which it is", true, nil, []string{failoverKey},
			[]string{"database was not unlocked: it is held by a run that has not said which"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, state := withSharedStore(t), t.TempDir()
			if tt.runLocked {
				s.die(t, state, failoverKey, nil)
			}
			s.die(t, state, databaseKey, tt.rec)

			// A run is refused first, and told how to go on.
			out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
			refusedFor(t, out, err, "database is held by another run")
			if tt.rec != nil && !strings.Contains(err.Error(), "its lock ends by itself within 3 minutes, or: tool --state-dir "+state+" "+tt.rec.Holder.Action+" --unlock --reason 'why'") {
				t.Errorf("message: %v", err)
			}

			out = unlock(t, state)
			slices.Sort(s.unlocked)
			if !slices.Equal(s.unlocked, tt.unlocked) {
				t.Errorf("unlocked %q, want %q\n%s", s.unlocked, tt.unlocked, out)
			}
			for _, want := range tt.says {
				if !strings.Contains(out, want) {
					t.Errorf("want %q in:\n%s", want, out)
				}
			}
			for _, want := range tt.history {
				if h := history(t, state); !strings.Contains(h, want) {
					t.Errorf("want %q in the history:\n%s", want, h)
				}
			}
		})
	}
}

func TestARecordThatCantBeWritten(t *testing.T) {
	full := errors.New("the bucket is full")
	t.Run("at the start, nothing runs and nothing stays held", func(t *testing.T) {
		s, state := withSharedStore(t), t.TempDir()
		step := &fakeStep{name: "failover"}
		systems := touchTool(act("failover", step, Touch{What: "a"}, database))
		s.failSave = func(key string, data []byte) error {
			if key == databaseKey && data != nil {
				return full
			}
			return nil
		}
		out, err := run(t, state, systems, "postgres", "cluster", "failover")
		if ExitCode(err) != ExitFailed || !errors.Is(err, full) || !strings.Contains(err.Error(), "lock database: the record of who holds it couldn't be written") {
			t.Errorf("exit %d, %v\n%s", ExitCode(err), err, out)
		}
		if step.checks != 0 {
			t.Error("a step was checked")
		}
		s.failSave = nil
		if out, err := run(t, state, systems, "postgres", "cluster", "failover"); err != nil || strings.Contains(out, "note:") {
			t.Errorf("the next run: %v\n%s", err, out)
		}
		noThings(t, state)
	})
	t.Run("at the end, the run's result stands", func(t *testing.T) {
		s, state := withSharedStore(t), t.TempDir()
		systems := touchTool(act("failover", &fakeStep{name: "failover"}, database))
		s.failSave = func(key string, data []byte) error {
			if key == databaseKey && data == nil {
				return full
			}
			return nil
		}
		out, err := run(t, state, systems, "postgres", "cluster", "failover")
		if err != nil || !strings.Contains(out, "warning: the end of this run couldn't be recorded on database: the bucket is full") {
			t.Errorf("%v\n%s", err, out)
		}
	})
}

// loseStep takes the lease of a thing away while it is applied.
type loseStep struct {
	fakeStep
	lost chan struct{}
}

func (s *loseStep) Apply(ctx context.Context, _ *engine.Env) error {
	close(s.lost)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return errors.New("the run was not stopped")
	}
}

func TestALostThingStopsTheRunAndUndoesNothing(t *testing.T) {
	s, state := withSharedStore(t), t.TempDir()
	lost := make(chan struct{})
	s.lost[databaseKey] = lost
	first, undo, last := &fakeStep{name: "first"}, &fakeStep{name: "undo-first"}, &fakeStep{name: "last"}
	failover := Action{Name: "failover", Touches: []Touch{database},
		Steps: []engine.Step{engine.Undo(first, undo), &loseStep{fakeStep{name: "lose"}, lost}, last}}
	out, err := run(t, state, touchTool(failover), "postgres", "cluster", "failover", "--undo-on-failure")
	if !errors.Is(err, engine.ErrLockLost) {
		t.Fatalf("%v\n%s", err, out)
	}
	if first.applies != 1 || undo.applies != 0 || last.applies != 0 {
		t.Errorf("first %d, undo %d, last %d\n%s", first.applies, undo.applies, last.applies, out)
	}
}

func TestThingsStayHeldThroughTheUndo(t *testing.T) {
	state := t.TempDir()
	first, undo := &fakeStep{name: "first"}, &fakeStep{name: "undo-first"}
	broken := &fakeStep{name: "broken", applyErr: errors.New("no")}
	failover := Action{Name: "failover", Steps: []engine.Step{engine.Undo(first, undo), broken}, Touches: []Touch{database}}
	systems := touchTool(failover, act("upgrade", &fakeStep{name: "upgrade"}, database))
	ran := false
	undo.onApply = func() {
		ran = true
		out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
		refusedFor(t, out, err, "database is held by another run")
	}
	if out, err := run(t, state, systems, "postgres", "cluster", "failover", "--undo-on-failure"); ExitCode(err) == 0 || !ran {
		t.Fatalf("ran=%v err=%v\n%s", ran, err, out)
	}
}

// After --undo-on-failure the note goes only when the failure changed nothing
// itself and everything before it was undone.
func TestAnUndoneRunIsNotedOnlyWhenSomethingIsLeft(t *testing.T) {
	no := errors.New("no")
	undo := []string{"--undo-on-failure"}
	for _, tt := range []struct {
		name  string
		runs  [][]string  // the failovers that fail
		undo  *fakeStep   // nil: the first step has no undo
		last  engine.Step // the one that fails
		noted bool
	}{
		{"a check failed", [][]string{undo}, &fakeStep{name: "undo-first"}, &failingCheck{}, false},
		{"a check that is the apply failed, the rest undone", [][]string{undo}, &fakeStep{name: "undo-first"}, &checkApplies{}, true},
		{"a refused gate undoes nothing", [][]string{undo}, &fakeStep{name: "undo-first"}, &engine.Gate{StepName: "go", Summary: "Go on?"}, true},
		{"an apply failed", [][]string{undo}, &fakeStep{name: "undo-first"}, &fakeStep{name: "broken", applyErr: no}, true},
		{"a verify failed", [][]string{undo}, &fakeStep{name: "undo-first"}, &fakeStep{name: "broken", noEffect: true}, true},
		{"a step was retried", [][]string{undo}, &fakeStep{name: "undo-first"}, engine.Limit(&failingCheck{}, engine.Limits{Attempts: 2}), true},
		// An earlier invocation may have left half of a step, and this one
		// can't tell.
		{"undone on a resume", [][]string{nil, {"--resume", "--undo-on-failure"}}, &fakeStep{name: "undo-first"}, &failingCheck{}, true},
		{"the undo failed", [][]string{undo}, &fakeStep{name: "undo-first", applyErr: no}, &failingCheck{}, true},
		{"a step has no undo", [][]string{undo}, nil, &failingCheck{}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			var first engine.Step = &fakeStep{name: "first"}
			if tt.undo != nil {
				first = engine.Undo(first, tt.undo)
			}
			// A second step with an undo, so that there is one to run when the
			// first has none.
			second := engine.Undo(&fakeStep{name: "second"}, &fakeStep{name: "undo-second"})
			failover := Action{Name: "failover", Touches: []Touch{database}, Steps: []engine.Step{first, second, tt.last}}
			systems := touchTool(failover, act("upgrade", &fakeStep{name: "upgrade"}, database))
			for _, flags := range tt.runs {
				args := append([]string{"postgres", "cluster", "failover"}, flags...)
				if out, err := runIn(t, state, strings.NewReader("no\n"), systems, args...); err == nil {
					t.Fatalf("it did not fail\n%s", out)
				}
			}
			out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
			if err != nil || strings.Contains(out, "touched database and did not finish") != tt.noted {
				t.Errorf("noted should be %v: %v\n%s", tt.noted, err, out)
			}
		})
	}
}

// An undone run says nothing of its own, and takes nothing from what an earlier
// run of the same action left.
func TestAnUndoneRunKeepsAnEarlierRunsNote(t *testing.T) {
	state := t.TempDir()
	again := &fakeStep{name: "again"}
	failover := Action{Name: "failover", Touches: []Touch{database}, Steps: []engine.Step{
		&fakeStep{name: "kept"}, engine.Undo(again, &fakeStep{name: "undo-again"}), &failingCheck{}}}
	systems := touchTool(failover, act("upgrade", &fakeStep{name: "upgrade"}, database))
	for _, flags := range [][]string{nil, {"--undo-on-failure"}} {
		again.done = false
		if out, err := run(t, state, systems, append([]string{"postgres", "cluster", "failover"}, flags...)...); err == nil {
			t.Fatalf("it did not fail\n%s", out)
		}
	}
	out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
	if err != nil || !strings.Contains(out, "touched database and did not finish") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestUnlockBuildsOnlyForWhatTouches(t *testing.T) {
	broken := func(touches ...Touch) Action {
		return Action{Name: "failover", Touches: touches,
			Build: func(Values) ([]engine.Step, error) { return nil, errors.New("the inventory is down") }}
	}
	for _, tt := range []struct {
		name    string
		touches []Touch
		says    bool
	}{
		{"nothing declared", nil, false},
		{"a thing declared", []Touch{database}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, state := withSharedStore(t), t.TempDir()
			s.die(t, state, failoverKey, nil)
			out, err := run(t, state, touchTool(broken(tt.touches...)), "postgres", "cluster", "failover", "--unlock", "--reason", "gone")
			if err != nil || !slices.Equal(s.unlocked, []string{failoverKey}) || !strings.Contains(out, "unlocked postgres cluster failover") {
				t.Errorf("unlocked %q: %v\n%s", s.unlocked, err, out)
			}
			said := strings.Contains(out, "the things it locks weren't looked at: the inventory is down")
			if said != tt.says {
				t.Errorf("said=%v, want %v:\n%s", said, tt.says, out)
			}
		})
	}
}

// The command a refused run prints is the one that runs: it leaves out what the
// target sets, keeps an empty value the environment would fill, and begins with
// what the tool needs.
func TestTheUnlockCommandCanBePasted(t *testing.T) {
	s, state := withSharedStore(t), t.TempDir()
	config := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(config, []byte(`{"targets":{"prod":{"settings":{"host":"db-1"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REGION", "eu")
	failover := Action{Name: "failover", Touches: []Touch{database},
		Params: []Param{{Name: "host", Required: true}, {Name: "name"}, {Name: "region", Env: "REGION"}},
		Build:  func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "f"}}, nil }}
	systems := touchTool(failover, act("upgrade", &fakeStep{name: "upgrade"}, database))
	const key = thingsDir + "/target-prod/database"
	rec := holds("postgres cluster failover", "postgres/cluster/failover/elsewhere")
	rec.Holder.Target, rec.Holder.Params = "prod", map[string]string{"host": "db-1", "name": "my orders", "region": ""}
	s.die(t, state, key, rec)

	out, err := run(t, state, systems, "--config", config, "--target", "prod", "postgres", "cluster", "upgrade")
	refusedFor(t, out, err, "database on prod is held by another run")
	want := "or: tool --state-dir " + state + " --config " + config + " --target prod postgres cluster failover '--name=my orders' --region= --unlock --reason 'why'"
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("message: %v\nwant it to end %q", err, want)
	}
}

// loseOn takes the lease of a thing away while target a is applied, and calls
// then once the run has been stopped for it.
type loseOn struct {
	fakeStep
	lost    chan struct{}
	then    func()
	applied []string
}

func (s *loseOn) Check(_ context.Context, env *engine.Env) (bool, error) {
	return slices.Contains(s.applied, env.Target()), nil
}

func (s *loseOn) Apply(ctx context.Context, env *engine.Env) error {
	s.applied = append(s.applied, env.Target())
	if env.Target() != "a" {
		return nil
	}
	close(s.lost)
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		return errors.New("the run was not stopped")
	}
	if s.then != nil {
		s.then()
	}
	return ctx.Err()
}

// A lock lost on a thing ends the run as locked, not as interrupted, unless a
// signal stopped it too. In a fleet it is one target's result: the others run,
// and a canary that lost its lock stops the fleet as any canary that failed.
func TestALostThingIsNotAnInterruption(t *testing.T) {
	const cfg = `{"targets": {"a": {}, "b": {}, "c": {}}}`
	for _, tt := range []struct {
		name    string
		args    []string
		signal  bool
		code    int
		applied []string
		out     string
	}{
		{"one run", []string{"--target", "a"}, false, ExitLocked, []string{"a"}, `"result":"locked","exit_code":4`},
		{"then SIGTERM", []string{"--target", "a"}, true, ExitTerminated, []string{"a"}, `"result":"terminated","exit_code":143`},
		{"fleet", []string{"--targets", "*"}, false, ExitLocked, []string{"a", "b", "c"}, `"result":"locked","exit_code":4`},
		{"canary", []string{"--targets", "*", "--canary", "1"}, false, ExitLocked, []string{"a"}, `"result":"locked","exit_code":4`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := withSharedStore(t)
			lost := make(chan struct{})
			s.lost[thingsDir+"/target-a/database"] = lost
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			step := &loseOn{name: "lose", lost: lost}
			if tt.signal {
				step.then = func() { cancel(signalError{syscall.SIGTERM}) }
			}
			args := append([]string{"--config", writeConfig(t, cfg), "postgres", "cluster", "failover", "--output", "json"}, tt.args...)
			out, errOut, err := execute(ctx, t.TempDir(), touchTool(act("failover", step, database)), strings.NewReader(""), args...)
			if ExitCode(err) != tt.code {
				t.Errorf("exit %d, want %d: %v\n%s\n%s", ExitCode(err), tt.code, err, out, errOut)
			}
			if !slices.Equal(step.applied, tt.applied) {
				t.Errorf("applied %v, want %v", step.applied, tt.applied)
			}
			if !strings.Contains(out, tt.out) || tt.code == ExitLocked && strings.Contains(out, `"result":"interrupted"`) {
				t.Errorf("no %s, or an interruption, in:\n%s", tt.out, out)
			}
		})
	}
}

// A lock lost just as --undo-on-failure takes the run's own lock again ends
// the run as locked, saying why, and a signal still wins. The undo never
// began, so the command it hints at doesn't resume one, and it works.
func TestALockLostWhileTheUndoTakesTheRunsLock(t *testing.T) {
	for _, signal := range []bool{false, true} {
		code := ExitLocked
		if signal {
			code = ExitTerminated
		}
		t.Run(map[bool]string{false: "lost", true: "lost, then SIGTERM"}[signal], func(t *testing.T) {
			s := withSharedStore(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			lost, taken := make(chan struct{}), 0
			// The thing's lock, the run's own, and the run's own again for the undo.
			s.taking = func(run context.Context, key string) error {
				taken++
				switch taken {
				case 1:
					s.lost[key] = lost
				case 3:
					close(lost)
					select {
					case <-run.Done():
					case <-time.After(10 * time.Second):
						return errors.New("the run was not stopped")
					}
					if signal {
						cancel(signalError{syscall.SIGTERM})
					}
					return run.Err()
				}
				return nil
			}
			undo := &fakeStep{name: "undo-first"}
			failover := Action{Name: "failover", Touches: []Touch{database},
				Steps: []engine.Step{engine.Undo(&fakeStep{name: "first"}, undo), &fakeStep{name: "broken", applyErr: errors.New("broken")}}}
			dir := t.TempDir()
			out, errOut, err := execute(ctx, dir, touchTool(failover), strings.NewReader(""), "postgres", "cluster", "failover", "--undo-on-failure")
			if taken != 3 || undo.applies != 0 {
				t.Fatalf("took %d locks, undone %d times: %v", taken, undo.applies, err)
			}
			if ExitCode(err) != code || !errors.Is(err, engine.ErrLockLost) || strings.Contains(err.Error(), "context canceled") {
				t.Errorf("exit %d, want %d: %v\n%s\n%s", ExitCode(err), code, err, out, errOut)
			}
			_, hint, ok := strings.Cut(err.Error(), "with --revert ")
			if !ok {
				t.Fatalf("no command to undo it with: %v", err)
			}
			s.taking = nil
			clear(s.lost)
			args := append([]string{"postgres", "cluster", "failover", "--revert"}, strings.Fields(hint)...)
			out, errOut, err = execute(t.Context(), dir, touchTool(failover), strings.NewReader(""), args...)
			if err != nil || undo.applies != 1 {
				t.Errorf("%v: exit %d, undone %d times: %v\n%s\n%s", args, ExitCode(err), undo.applies, err, out, errOut)
			}
		})
	}
}

// A lock lost while the run still takes others, which the store answers with
// the context's error, ends the run as locked too, and a signal still wins.
func TestALockLostWhileTheRunTakesOthers(t *testing.T) {
	queue := Touch{What: "queue"}
	two := func() []System { return touchTool(act("failover", &fakeStep{name: "failover"}, database, queue)) }
	one := func() []System { return touchTool(act("failover", &fakeStep{name: "failover"}, database)) }
	// db cluster failover, which uses db replica rebuild, touching the database.
	used := func() []System {
		sys := (&composeTool{pre: &fakeStep{name: "pre"}, post: &fakeStep{name: "post"}, a: &fakeStep{name: "a"}, ua: &fakeStep{name: "ua"}, b: &fakeStep{name: "b"}}).systems()
		sys[0].Resources[1].Actions[0].Touches = []Touch{database}
		return sys
	}
	composite := []string{"db", "cluster", "failover", "--standby", "db2"}
	plain := []string{"postgres", "cluster", "failover"}
	for _, tt := range []struct {
		name    string
		systems func() []System
		args    []string
		at      int // the lock being taken when the first one is lost
	}{
		{"a second thing", two, plain, 2},
		{"a used action's lock", used, composite, 2},
		{"the run's own lock", one, plain, 2},
		{"the run's own lock, after a used one", used, composite, 3},
	} {
		for _, signal := range []bool{false, true} {
			name, code := tt.name, ExitLocked
			if signal {
				name, code = name+", then SIGTERM", ExitTerminated
			}
			t.Run(name, func(t *testing.T) {
				s := withSharedStore(t)
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				lost, taken := make(chan struct{}), 0
				s.taking = func(run context.Context, key string) error {
					taken++
					switch taken {
					case 1:
						s.lost[key] = lost
					case tt.at:
						close(lost)
						select {
						case <-run.Done():
						case <-time.After(10 * time.Second):
							return errors.New("the run was not stopped")
						}
						if signal {
							cancel(signalError{syscall.SIGTERM})
						}
						return run.Err()
					}
					return nil
				}
				out, errOut, err := execute(ctx, t.TempDir(), tt.systems(), strings.NewReader(""), append(slices.Clone(tt.args), "--output", "json")...)
				if taken < tt.at || ExitCode(err) != code || !errors.Is(err, engine.ErrLockLost) {
					t.Errorf("took %d locks; exit %d, want %d: %v\n%s\n%s", taken, ExitCode(err), code, err, out, errOut)
				}
			})
		}
	}
}

// A check that is the apply and fails may have made part of its change, also
// when no other step of the run changed anything.
func TestACheckThatIsTheApplyLeavesANote(t *testing.T) {
	state := t.TempDir()
	systems := touchTool(act("failover", &checkApplies{}, database), act("upgrade", &fakeStep{name: "upgrade"}, database))
	if out, err := run(t, state, systems, "postgres", "cluster", "failover"); err == nil {
		t.Fatalf("it did not fail\n%s", out)
	}
	out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
	if err != nil || !strings.Contains(out, "touched database and did not finish") {
		t.Errorf("%v\n%s", err, out)
	}
}

// checkApplies fails at a check that is its change, so it may have made part of it.
type checkApplies struct{ failingCheck }

func (*checkApplies) Lint() []engine.Finding {
	return []engine.Finding{{Rule: engine.RuleCheckIsApply}}
}

// A lock lost inside the undo's step, and then SIGTERM: the exit code and the
// webhook's end message of the undo say the same.
func TestASignalAfterALockLostInTheUndoIsWhatTheWebhookSays(t *testing.T) {
	for _, signal := range []bool{false, true} {
		code, result := ExitLocked, "locked"
		if signal {
			code, result = ExitTerminated, "terminated"
		}
		t.Run(result, func(t *testing.T) {
			hook := newHookServer(t)
			t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
			s := withSharedStore(t)
			lost := make(chan struct{})
			s.lost[thingsDir+"/target-a/database"] = lost
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			undo := &loseOn{name: "undo-first", lost: lost}
			if signal {
				undo.then = func() { cancel(signalError{syscall.SIGTERM}) }
			}
			failover := Action{Name: "failover", Touches: []Touch{database},
				Steps: []engine.Step{engine.Undo(&fakeStep{name: "first"}, undo), &fakeStep{name: "broken", applyErr: errors.New("broken")}}}
			cfg := writeConfig(t, `{"targets": {"a": {"webhook": "env:TEST_RUN_WEBHOOK"}}}`)
			_, errOut, err := execute(ctx, t.TempDir(), touchTool(failover), strings.NewReader(""), "--config", cfg, "--target", "a", "postgres", "cluster", "failover", "--undo-on-failure")
			if ExitCode(err) != code {
				t.Errorf("exit %d, want %d: %v\n%s", ExitCode(err), code, err, errOut)
			}
			bodies := hook.bodies()
			if len(bodies) == 0 || !strings.Contains(bodies[len(bodies)-1], `"result":"`+result+`"`) {
				t.Errorf("the undo's end message, want %q: %q", result, bodies)
			}
		})
	}
}
