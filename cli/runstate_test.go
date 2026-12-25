package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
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
			lines: []auditLine{start, step(40, "two", engine.Awaiting), {Time: at.Add(50 * time.Second), Step: "two", Result: "confirmed", Via: "confirm"}},
			want:  "waiting for group dba to confirm two, 1m0s", rest: []string{"one", "three"}},
		{name: "the wait ran out", result: "failed", steps: steps,
			lines: []auditLine{start, step(40, "two", engine.Awaiting), {Time: at.Add(50 * time.Second), Run: "end", Result: "failed"}},
			want:  "waiting for group dba to confirm two, 1m0s (the run has ended: resume it after their answer)", rest: []string{"one", "three"}},
		{name: "failed", result: "failed", steps: steps,
			lines: []auditLine{start, step(1, "one", engine.Failed)}, rest: []string{"two", "three"}},
		{name: "ok", result: "ok", steps: steps, lines: []auditLine{start, step(1, "one", engine.Applied)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &runInfo{Result: tt.result, Resumable: tt.resumable, Lines: tt.lines}
			n := r.now(tt.lock, tt.steps)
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
