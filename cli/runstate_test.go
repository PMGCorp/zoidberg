package cli

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

func TestRunNow(t *testing.T) {
	steps := []engine.Step{&fakeStep{name: "one"}, &engine.Manual{StepName: "two"}, &fakeStep{name: "three"}}
	at := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	start := auditLine{Time: at, Run: "start"}
	step := func(after int, name string, result engine.Result) auditLine {
		return auditLine{Time: at.Add(time.Duration(after) * time.Second), Step: name, Result: string(result), Who: "group dba"}
	}
	tests := []struct {
		name      string
		result    string
		resumable bool
		lock      lockState
		steps     []engine.Step
		lines     []auditLine
		failed    string // the run's failed step
		want      string
		rest      []string
	}{
		{name: "running", result: "unfinished", resumable: true, lock: lockHeld, steps: steps,
			lines: []auditLine{start, step(10, "one", engine.Applied)},
			want:  "running: two (step 2 of 3), 1m30s; it may be asking in its own terminal", rest: []string{"three"}},
		{name: "running, steps unknown", result: "unfinished", resumable: true, lock: lockHeld,
			lines: []auditLine{start, step(10, "one", engine.Applied)}, want: "running, after one"},
		{name: "a resume starts the count again", result: "unfinished", resumable: true, lock: lockHeld, steps: steps,
			lines: []auditLine{start, step(1, "one", engine.Applied), step(2, "two", engine.Confirmed), {Time: at.Add(40 * time.Second), Run: "start", Resume: true}},
			want:  "running: one (step 1 of 3), 1m0s", rest: []string{"three"}},
		{name: "stopped", result: "unfinished", resumable: true, lock: lockFree, steps: steps,
			lines: []auditLine{start, step(10, "one", engine.Applied)},
			want:  "stopped at two (step 2 of 3): no end recorded", rest: []string{"three"}},
		{name: "stopped before a step", result: "unfinished", lock: lockFree,
			lines: []auditLine{start}, want: "stopped before any step: no end recorded"},
		{name: "another run holds the lock", result: "unfinished", lock: lockHeld, steps: steps,
			lines: []auditLine{start}, want: "unfinished, at one (step 1 of 3)", rest: []string{"two", "three"}},
		{name: "the lock can't be read", result: "unfinished", resumable: true, steps: steps,
			lines: []auditLine{start}, want: "unfinished, at one (step 1 of 3)", rest: []string{"two", "three"}},
		{name: "a step has failed and the end isn't written", result: "unfinished", resumable: true, lock: lockHeld, steps: steps,
			lines: []auditLine{start, step(1, "one", engine.Failed)}, want: "running, after one", rest: []string{"two", "three"}},
		{name: "waiting", result: "unfinished", resumable: true, lock: lockHeld, steps: steps,
			lines: []auditLine{start, step(1, "one", engine.Applied), step(40, "two", engine.Awaiting)},
			want:  "waiting for group dba to confirm two, 1m0s", rest: []string{"three"}},
		{name: "another person has answered, the run has not yet", result: "unfinished", resumable: true, lock: lockHeld, steps: steps,
			lines: []auditLine{start, step(10, "one", engine.Applied), step(40, "two", engine.Awaiting), {Time: at.Add(50 * time.Second), Step: "two", Result: "confirmed", Via: "confirm"}},
			want:  "running: two (step 2 of 3), 1m30s", rest: []string{"three"}},
		{name: "killed while waiting, then answered", result: "unfinished", resumable: true, lock: lockFree, steps: steps,
			lines: []auditLine{start, step(10, "one", engine.Applied), step(40, "two", engine.Awaiting), {Time: at.Add(50 * time.Second), Step: "two", Result: "confirmed", Via: "confirm"}},
			want:  "stopped at two (step 2 of 3): no end recorded", rest: []string{"three"}},
		{name: "the wait ran out", result: "failed", steps: steps,
			lines: []auditLine{start, step(40, "two", engine.Awaiting), {Time: at.Add(50 * time.Second), Run: "end", Result: "failed"}},
			want:  "waiting for group dba to confirm two, 1m0s (the run has ended: resume it after their answer)", rest: []string{"one", "three"}},
		{name: "killed while waiting, and an answer would be in the store", result: "unfinished", resumable: true, lock: lockFree, steps: steps,
			lines: []auditLine{start, {Time: at.Add(40 * time.Second), Step: "two", Result: string(engine.Awaiting), Who: "group dba", Ask: "a1"}},
			want:  "ended while waiting for group dba to confirm two; their answer, if given, isn't shown here: resume it to go on", rest: []string{"one", "three"}},
		{name: "the step that was waiting has failed", result: "failed", failed: "two", steps: steps,
			lines: []auditLine{start, step(40, "two", engine.Awaiting)}, rest: []string{"one", "three"}},
		{name: "failed", result: "failed", steps: steps,
			lines: []auditLine{start, step(1, "one", engine.Failed)}, rest: []string{"two", "three"}},
		{name: "ok", result: "ok", steps: steps, lines: []auditLine{start, step(1, "one", engine.Applied)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &runInfo{Result: tt.result, Resumable: tt.resumable, Lines: tt.lines, FailedStep: tt.failed}
			n := r.now(tt.lock, tt.steps)
			// Only the newest run can hold the lock: an older one, killed, is
			// not "still running" while another holds it.
			if held := tt.lock == lockHeld && tt.name != "another run holds the lock"; n.held != held {
				t.Errorf("held = %t, want %t", n.held, held)
			}
			if got := n.text(at.Add(100 * time.Second)); got != tt.want {
				t.Errorf("now = %q\nwant  %q", got, tt.want)
			}
			if got := r.notStarted(n, tt.steps); !slices.Equal(got, tt.rest) {
				t.Errorf("not started = %v, want %v", got, tt.rest)
			}
		})
	}
}

// stateTool is s r ship, three steps built from a value, with a hook on the
// second.
func stateTool(second *fakeStep, version string) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship", Version: version, Params: []Param{{Name: "host"}},
		Build: func(v Values) ([]engine.Step, error) {
			if v["host"] == "" {
				return nil, errors.New("no host")
			}
			return []engine.Step{&fakeStep{name: "one"}, second, &fakeStep{name: "three"}}, nil
		},
	}}}}}}
}

func TestRunsShowSaysWhereARunIs(t *testing.T) {
	for _, target := range []bool{false, true} {
		t.Run(map[bool]string{false: "no target", true: "a target that asks first"}[target], func(t *testing.T) {
			dir := t.TempDir()
			args := []string{"s", "r", "ship", "--host=a"}
			if target {
				args = append([]string{"--config", writeConfig(t, `{"targets": {"prod": {"settings": {}, "confirm": true}}}`), "--target", "prod"}, args...)
				args = append(args, "--yes")
			}
			second := &fakeStep{name: "two", applyErr: errors.New("broken")}
			var during string
			var log []byte
			second.onApply = func() {
				systems := stateTool(&fakeStep{name: "two"}, "")
				out, err := run(t, dir, systems, "runs", "show", latestRun(t, dir, systems))
				if err != nil {
					t.Error(err)
				}
				during = out
				var paths []string
				_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
					if err == nil && d.Name() == "audit.jsonl" {
						paths = append(paths, p)
					}
					return nil
				})
				if len(paths) != 1 {
					t.Fatalf("audit logs: %v", paths)
				}
				log, _ = os.ReadFile(paths[0])
				rel, _ := filepath.Rel(dir, paths[0])
				// The same history with nothing holding a lock: a run that was killed.
				killed := t.TempDir()
				if err := os.MkdirAll(filepath.Dir(filepath.Join(killed, rel)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(killed, rel), log, 0o600); err != nil {
					t.Fatal(err)
				}
				out, err = run(t, killed, systems, "runs", "show", latestRun(t, killed, systems))
				if err != nil {
					t.Error(err)
				}
				during += "---\n" + out
			}
			if out, err := run(t, dir, stateTool(second, ""), args...); err == nil {
				t.Fatalf("the run didn't fail:\n%s", out)
			}
			running, stopped, _ := strings.Cut(during, "---\n")
			num, of := "2", "3"
			if target {
				num, of = "3", "4" // the gate that shows the target
			}
			for name, want := range map[string][]string{
				"running": {"now      running: two (step " + num + " of " + of + "), ", "            running     two\n", "            not started three\n"},
				"stopped": {"now      stopped at two (step " + num + " of " + of + "): no end recorded\n", "            not started three\n"},
			} {
				out := map[string]string{"running": running, "stopped": stopped}[name]
				for _, w := range want {
					if !strings.Contains(out, w) {
						t.Errorf("%s: no %q in\n%s", name, w, out)
					}
				}
			}
			if strings.Contains(stopped, "running     two") {
				t.Errorf("a stopped run has a running step:\n%s", stopped)
			}

			id := latestRun(t, dir, stateTool(second, ""))
			failed, err := run(t, dir, stateTool(second, ""), "runs", "show", id)
			if err != nil || strings.Contains(failed, "\nnow ") || !strings.Contains(failed, "            not started three\n") {
				t.Errorf("failed run: %v\n%s", err, failed)
			}
			// A tool whose steps are not the ones that ran names none of them.
			changed, err := run(t, dir, stateTool(second, "2"), "runs", "show", id)
			if err != nil || strings.Contains(changed, "not started") {
				t.Errorf("changed tool: %v\n%s", err, changed)
			}
		})
	}
}

// hookedStore runs hook when a lock is asked about, and then gives its error or
// the lock's own answer.
type hookedStore struct {
	store.Store
	hook func() error
}

func (s hookedStore) Dir(key string) store.Dir { return hookedDir{s.Store.Dir(key), s.hook} }

type hookedDir struct {
	store.Dir
	hook func() error
}

func (d hookedDir) Held(ctx context.Context) error {
	if err := d.hook(); err != nil {
		return err
	}
	return d.Dir.Held(ctx)
}

// The screen's reading of a run that is going, one that ends between the read of
// its log and the question about its lock, and one whose lock can't be read.
func TestWatchReaderAsksTheLock(t *testing.T) {
	dir := t.TempDir()
	in, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	second := &fakeStep{name: "two", onApply: func() { close(in); <-release }}
	go func() {
		defer close(done)
		if out, err := run(t, dir, stateTool(second, ""), "s", "r", "ship", "--host=a"); err != nil {
			t.Error(err, out)
		}
	}()
	<-in
	finish := sync.OnceFunc(func() { close(release); <-done })
	defer finish()

	read := func(hook func() error) string {
		t.Helper()
		none := ""
		rd := &runReader{g: &globals{tool: "tool", config: &none, stateDir: &none}, st: hookedStore{store.Local(dir), hook},
			q: runQuery{limit: 20}, steps: map[string][]engine.Step{}, commands: map[string]string{}}
		got := rd.read(t.Context(), nil)
		if got.err != nil || len(got.list) != 1 {
			t.Fatal(got.err, len(got.list))
		}
		return got.list[0].r.Result + ": " + got.list[0].now.text(time.Now())
	}
	if got := read(func() error { return nil }); !strings.Contains(got, "running") {
		t.Errorf("a run that is going: %q", got)
	}
	if got := read(func() error { return errors.New("no answer") }); strings.Contains(got, "stopped") || strings.Contains(got, "running") {
		t.Errorf("a lock that can't be read: %q", got)
	}
	if got := read(func() error { finish(); return nil }); got != "ok: " {
		t.Errorf("a run that ends before its lock is asked: %q", got)
	}
}

// A run whose process is gone, with no end in its log, is read as stopped, and
// one whose log is removed is no longer in the history.
func TestWatchReaderStoppedAndGone(t *testing.T) {
	dir := t.TempDir()
	st := store.Local(dir)
	a, err := st.Dir("s/r/ship").Audit().Appender(t.Context(), "dead0000")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(a.Append([]byte(`{"run_id":"dead0000","time":"2026-03-02T10:00:00Z","action":"s r ship","run":"start"}`)), a.Close()); err != nil {
		t.Fatal(err)
	}
	none := ""
	rd := &runReader{g: &globals{tool: "tool", config: &none, stateDir: &none}, st: st, q: runQuery{limit: 20},
		steps: map[string][]engine.Step{}, commands: map[string]string{}}
	list := rd.read(t.Context(), nil)
	if list.err != nil || len(list.list) != 1 || list.list[0].now.state != nowStopped {
		t.Fatalf("%v: %+v", list.err, list.list)
	}
	if err := os.RemoveAll(filepath.Join(dir, "s")); err != nil {
		t.Fatal(err)
	}
	if got := rd.read(t.Context(), list.list[0].r); !errors.Is(got.err, errGone) {
		t.Errorf("a removed run: %v", got.err)
	}
}

// The log is read again after the lock is found free. A run resumed between
// the two is going, and a log that can't be read the second time says nothing:
// neither is stopped.
func TestWatchReaderDoesNotGuessStopped(t *testing.T) {
	const start = `{"run_id":"dead0000","time":"2026-03-02T10:00:00Z","action":"s r ship","run":"start"}`
	dead := func(t *testing.T) (store.Store, string) {
		t.Helper()
		dir := t.TempDir()
		st := store.Local(dir)
		a, err := st.Dir("s/r/ship").Audit().Appender(t.Context(), "dead0000")
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(a.Append([]byte(start)), a.Close()); err != nil {
			t.Fatal(err)
		}
		return st, filepath.Join(dir, "s", "r", "ship", "audit.jsonl")
	}
	for name, between := range map[string]func(st store.Store, log string) error{
		"resumed": func(st store.Store, _ string) error {
			a, err := st.Dir("s/r/ship").Audit().Appender(t.Context(), "dead0000")
			if err != nil {
				return err
			}
			line := strings.Replace(start, `"run":"start"`, `"run":"start","resume":true`, 1)
			return errors.Join(a.Append([]byte(line)), a.Close())
		},
		"the second read fails": func(_ store.Store, log string) error {
			return errors.Join(os.Remove(log), os.Mkdir(log, 0o700))
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, log := dead(t)
			none := ""
			rd := &runReader{g: &globals{tool: "tool", config: &none, stateDir: &none},
				st: hookedStore{st, sync.OnceValue(func() error {
					if err := between(st, log); err != nil {
						t.Error(err)
					}
					return nil
				})},
				q: runQuery{limit: 20}, steps: map[string][]engine.Step{}, commands: map[string]string{}}
			got := rd.read(t.Context(), nil)
			if got.err != nil || len(got.list) != 1 {
				t.Fatal(got.err, len(got.list))
			}
			if now := got.list[0].now; now.state != nowUnknown {
				t.Errorf("now = %q", now.text(time.Now()))
			}
		})
	}
}
