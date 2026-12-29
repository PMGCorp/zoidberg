package cli

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

// cutLog ends the history of the runs in state as a kill would have: with the
// first line that holds mark. It returns the log's path.
func cutLog(t *testing.T, state, mark string) string {
	t.Helper()
	var log string
	err := filepath.WalkDir(state, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "audit.jsonl" {
			log = path
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var kept strings.Builder
	for line := range strings.Lines(string(data)) {
		kept.WriteString(line)
		if strings.Contains(line, mark) {
			if err := os.WriteFile(log, []byte(kept.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			return log
		}
	}
	t.Fatalf("no line with %s in:\n%s", mark, data)
	return ""
}

// killedNote is what a revert says of a step that a killed run was at.
func killedNote(step string) string {
	return `note: step "` + step + `" was in progress when the run stopped, with no end recorded, and may have changed something`
}

// Where a run was killed decides which step, if any, a revert names.
func TestRevertOfACutRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		done    []string // steps that are done before the run
		mark    string   // the last line the run wrote
		want    []string
		not     []string
		undone  int // undos that ran
		unnamed bool
	}{
		{name: "between two steps", mark: `"step":"a","result":"applied"`,
			want: []string{"undoing run ", killedNote("b")}, undone: 1},
		{name: "before any step", mark: `"run":"start"`,
			want: []string{"has no finished step to undo", killedNote("a")}, not: []string{"changed nothing"}},
		{name: "after the last step, before the end", mark: `"step":"c","result":"applied"`,
			want: []string{"undoing run "}, undone: 3, unnamed: true},
		{name: "after the last step, all found done", done: []string{"a", "b", "c"}, mark: `"step":"c","result":"skipped"`,
			want: []string{"changed nothing"}, unnamed: true},
	} {
		for _, extra := range [][]string{{"--dry-run"}, nil} {
			t.Run(tc.name+strings.Join(extra, ""), func(t *testing.T) {
				c := newRevCtx(t)
				for _, s := range []*fakeStep{c.tool.a, c.tool.b, c.tool.c} {
					s.done = slices.Contains(tc.done, s.name)
				}
				id := c.ship()
				cutLog(t, c.state, tc.mark)
				out, errOut, err := c.undo(id, extra...)
				all := out + errOut
				if err != nil {
					t.Fatalf("revert: %v\n%s", err, all)
				}
				for _, want := range tc.want {
					if !strings.Contains(all, want) {
						t.Errorf("no %q in:\n%s", want, all)
					}
				}
				for _, not := range tc.not {
					if strings.Contains(all, not) {
						t.Errorf("%q in:\n%s", not, all)
					}
				}
				if tc.unnamed && strings.Contains(all, "may have changed") {
					t.Errorf("a step is named:\n%s", all)
				}
				undone := c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies
				if extra == nil && undone != tc.undone {
					t.Errorf("%d undos ran, want %d\n%s", undone, tc.undone, all)
				}
			})
		}
	}
}

// A gate calls no Apply, so a run killed at one names no step: neither the
// target's own, which the tool's list of steps doesn't hold, nor one in it.
func TestRevertOfARunKilledAtAGate(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"sure": {"settings": {}, "confirm": true}}}`)
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b"}
	tool := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship",
		Steps: []engine.Step{engine.Undo(a, &fakeStep{name: "ua"}), &engine.Gate{StepName: "go on"}, engine.Undo(b, &fakeStep{name: "ub"})}}}}}}}
	for _, tc := range []struct {
		name string
		mark string
		want string
	}{
		{"the target's", `"run":"start"`, "changed nothing, so there is nothing to undo"},
		{"the action's", `"step":"a","result":"applied"`, "undoing run "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			a.done, b.done = false, false
			args := []string{"--config", cfg, "--target", "sure", "s", "r", "ship"}
			out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), append(args, "--yes", "--output", "json")...)
			if err != nil {
				t.Fatalf("%v\n%s\n%s", err, out, errOut)
			}
			id := runIDOf(t, out)
			cutLog(t, state, tc.mark)
			out, errOut, err = execute(t.Context(), state, tool, strings.NewReader(""), append(args, "--revert", id, "--dry-run")...)
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out+errOut, "may have changed") {
				t.Errorf("%v\n%s\n%s", err, out, errOut)
			}
		})
	}
}

// Other steps in the tool than the run had: which was in progress can't be
// told, and the revert says where to look.
func TestRevertOfACutRunWhoseStepsChanged(t *testing.T) {
	const lost = "note: the run stopped with no end recorded, and the steps this tool gives now aren't the ones the run had, so which step was in progress can't be told"
	for _, tc := range []struct{ name, mark, last string }{
		{"a step had finished", `"step":"a","result":"applied"`, ` (the last step it finished was "a"): check by hand`},
		{"none had", `"run":"start"`, "can't be told: check by hand"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRevCtx(t)
			id := c.ship()
			cutLog(t, c.state, tc.mark)
			c.tool.askBeforeC = true
			out, errOut, err := c.undo(id, "--dry-run")
			if err != nil || !strings.Contains(errOut, lost) || !strings.Contains(errOut, tc.last) || strings.Contains(out+errOut, "changed nothing") {
				t.Errorf("%v\n%s\n%s", err, out, errOut)
			}
		})
	}
}

// A lock that can't be read leaves it open whether the run is still going.
func TestRevertOfACutRunWhoseLockCantBeRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file that can't be opened")
	}
	c := newRevCtx(t)
	id := c.ship()
	log := cutLog(t, c.state, `"step":"a","result":"applied"`)
	if err := os.Chmod(filepath.Join(filepath.Dir(log), "state.json.lock"), 0); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := c.undo(id, "--dry-run")
	if err != nil || !strings.Contains(errOut, `note: the run has no recorded end, and step "b" may have changed something`) || strings.Contains(errOut, "stopped") {
		t.Errorf("%v\n%s\n%s", err, out, errOut)
	}
}

// A polling step calls no Apply, but when its check is its change the run may
// have made it.
func TestRevertOfARunKilledInAPollThatIsTheChange(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	step := engine.Limit(&pollIsChange{fakeStep{name: "b", done: true}}, engine.Limits{Poll: time.Second, Within: time.Minute})
	tool := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship",
		Steps: []engine.Step{step}}}}}}}
	state := t.TempDir()
	out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship", "--output", "json")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	id := runIDOf(t, out)
	cutLog(t, state, `"run":"start"`)
	out, errOut, err = execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship", "--revert", id, "--dry-run")
	if err != nil || !strings.Contains(errOut, killedNote("b")) || strings.Contains(out+errOut, "changed nothing") {
		t.Errorf("%v\n%s\n%s", err, out, errOut)
	}
}

type pollIsChange struct{ fakeStep }

func (*pollIsChange) Lint() []engine.Finding {
	return []engine.Finding{{Rule: engine.RuleCheckIsApply}}
}

// The first step's check fails, the run is resumed, and it is killed in that
// step's apply: the failure before the resume says nothing of the kill.
func TestRevertOfAResumeKilledWhereTheRunFailed(t *testing.T) {
	c := newRevCtx(t)
	c.tool.a.checkErr = errors.New("boom")
	id := c.ship()
	c.tool.a.checkErr = nil
	c.mustRun("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again")
	cutLog(t, c.state, "CHG-1 again")
	out, errOut, err := c.undo(id, "--dry-run")
	if err != nil || !strings.Contains(errOut, killedNote("a")) || strings.Contains(out+errOut, "changed nothing") {
		t.Errorf("%v\n%s\n%s", err, out, errOut)
	}
}

// Another run that holds the lock doesn't make a killed run one in progress.
func TestRevertOfACutRunWhileAnotherRuns(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	cutLog(t, c.state, `"step":"a","result":"applied"`)
	c.tool.a.done, c.tool.b.done = true, false
	asked := false
	c.tool.b.onApply = func() {
		asked = true
		out, errOut, err := c.undo(id, "--dry-run")
		if err != nil || !strings.Contains(errOut, killedNote("b")) || strings.Contains(out+errOut, "in progress,") {
			t.Errorf("%v\n%s\n%s", err, out, errOut)
		}
	}
	c.ship()
	if !asked {
		t.Error("the other run didn't get to b")
	}
}

// A manual step answered no that a resume then finds done may have been done
// by the run, and is named as that.
func TestRevertAfterADeclinedStepIsFoundDone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	told := false
	tool := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship",
		Steps: []engine.Step{&engine.Manual{StepName: "tell", Instruction: "tell them",
			Done: func(context.Context, *engine.Env) (bool, error) { return told, nil }}}}}}}}}
	state := t.TempDir()
	out, errOut, err := execute(t.Context(), state, tool, strings.NewReader("no\n"), "s", "r", "ship", "--output", "json")
	if err == nil {
		t.Fatalf("it did not fail\n%s\n%s", out, errOut)
	}
	id := runIDOf(t, out)
	told = true
	if out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship", "--resume"); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	out, errOut, err = execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship", "--revert", id, "--dry-run")
	if err != nil || !strings.Contains(errOut, `note: a resume found step "tell" done`) || strings.Contains(errOut, "was answered no") {
		t.Errorf("%v\n%s\n%s", err, out, errOut)
	}
}

// A run still going with no step to name, as at a poll: a dry run says so.
func TestRevertOfARunInProgressThatChangedNothing(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state := t.TempDir()
	step := &duringCheck{name: "b", done: true}
	tool := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship",
		Steps: []engine.Step{engine.Limit(step, engine.Limits{Poll: time.Second, Within: time.Minute})}}}}}}}
	asked := false
	step.do = func() {
		if asked {
			return
		}
		asked = true
		var id string
		log, err := os.ReadFile(filepath.Join(state, "s", "r", "ship", "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(log)) {
			_, rest, _ := strings.Cut(line, `"run_id":"`)
			id, _, _ = strings.Cut(rest, `"`)
		}
		out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship", "--revert", id, "--dry-run")
		if err != nil || !strings.Contains(out, "is in progress and has changed nothing yet") || strings.Contains(errOut, "may have changed") {
			t.Errorf("%v\n%s\n%s", err, out, errOut)
		}
	}
	if out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship"); err != nil || !asked {
		t.Errorf("asked %t: %v\n%s\n%s", asked, err, out, errOut)
	}
}

// duringCheck calls do while its check runs.
type duringCheck struct {
	fakeStep
	do func()
}

func (s *duringCheck) Check(ctx context.Context, env *engine.Env) (bool, error) {
	s.do()
	return s.fakeStep.Check(ctx, env)
}

// testdata/v0.30.0-killed-run is what a tool built with v0.30.0 left when it was
// killed (SIGKILL) in the apply of b, after a was applied. The user's name is
// replaced by "ops", and the build's mark of an unclean tree is taken off.
func TestRevertOfARunV0_30_0LeftKilled(t *testing.T) {
	state := t.TempDir()
	if err := os.CopyFS(state, os.DirFS(filepath.Join("testdata", "v0.30.0-killed-run"))); err != nil {
		t.Fatal(err)
	}
	a, ua := &fakeStep{name: "a", done: true}, &fakeStep{name: "un-a"}
	tool := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship",
		Steps: []engine.Step{engine.Undo(a, ua), engine.Undo(&fakeStep{name: "b"}, &fakeStep{name: "un-b"})}}}}}}}
	out, errOut, err := execute(t.Context(), state, tool, strings.NewReader(""), "s", "r", "ship", "--revert", "d2b521f8")
	if err != nil || !strings.Contains(errOut, killedNote("b")) || ua.applies != 1 {
		t.Errorf("a undone %d times: %v\n%s\n%s", ua.applies, err, out, errOut)
	}
}

// The action's version is part of what tells the run's steps from the tool's now.
func TestRevertOfACutRunOfAnActionWithAVersion(t *testing.T) {
	dir := t.TempDir()
	tool := stateTool(&fakeStep{name: "two"}, "2")
	out, err := run(t, dir, tool, "s", "r", "ship", "--host=a", "--output", "json")
	if err != nil {
		t.Fatal(err, out)
	}
	id := runIDOf(t, out)
	cutLog(t, dir, `"step":"one","result":"applied"`)
	out, err = run(t, dir, tool, "s", "r", "ship", "--host=a", "--revert", id, "--dry-run")
	if err != nil || !strings.Contains(out, killedNote("two")) {
		t.Errorf("err %v, no note of step two in:\n%s", err, out)
	}
}

// The history is read again under the lock with the action's version and the
// target, as the first time: a killed run that needs either to be told from the
// tool's steps now is still reverted.
func TestAKilledRunIsRevertedWithItsVersionAndTarget(t *testing.T) {
	t.Run("an action with a version", func(t *testing.T) {
		dir := t.TempDir()
		tool := stateTool(&fakeStep{name: "two"}, "2")
		out, err := run(t, dir, tool, "s", "r", "ship", "--host=a", "--output", "json")
		if err != nil {
			t.Fatal(err, out)
		}
		id := runIDOf(t, out)
		cutLog(t, dir, `"step":"one","result":"applied"`)
		// The steps have no undo, so the revert goes ahead and says so.
		out, err = run(t, dir, tool, "s", "r", "ship", "--host=a", "--revert", id)
		wantCode(t, err, ExitFailed, "can't be undone")
		if !strings.Contains(out, killedNote("two")) {
			t.Errorf("no note of step two in:\n%s", out)
		}
	})
	t.Run("a target that asks first", func(t *testing.T) {
		c := newRevCtx(t)
		c.cfg = writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "confirm": true}}}`)
		id := c.ship("--yes")
		cutLog(t, c.state, `"step":"a","result":"applied"`)
		if out, errOut, err := c.undo(id, "--yes"); err != nil || c.undone() != 1 {
			t.Errorf("undone %d: %v\n%s\n%s", c.undone(), err, out, errOut)
		}
	})
}
