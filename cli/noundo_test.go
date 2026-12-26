package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/printable"
)

// undoTool is an action where some steps have an undo and some don't, with a
// gate that shows the plan. none takes the undos away.
type undoTool struct {
	none, gone, broken, panics, extra bool
}

func (u *undoTool) systems() []System {
	name := "publish"
	if u.gone {
		name = "release"
	}
	return []System{{Name: "notes", Resources: []Resource{{Name: "site", Actions: []Action{{
		Name: name,
		Build: func(Values) ([]engine.Step, error) {
			if u.broken {
				return nil, errors.New("no such site")
			}
			if u.panics {
				panic("no such site")
			}
			write := engine.Step(engine.Undo(&fakeStep{name: "write"}, &fakeStep{name: "unwrite"}))
			if u.none {
				write = &fakeStep{name: "write"}
			}
			steps := []engine.Step{
				&engine.Gate{StepName: "sign off", Plan: true},
				write,
				&fakeStep{name: "send"},
				&fakeStep{name: "found", done: true},
				&engine.Manual{StepName: "tell", Instruction: "tell them"},
				engine.WaitFor("soak", time.Hour),
			}
			if u.extra {
				steps = append(steps, &fakeStep{name: "more"})
			}
			return steps, nil
		},
	}}}}}}
}

// A dry run, a gate that shows the plan and plan show name the same steps: the
// ones that would change something and have no undo, never a gate or a wait.
func TestStepsWithoutUndoAreNamed(t *testing.T) {
	const sentence = "no undo is declared for send, tell: --revert would leave what they change"
	for _, config := range []string{`{"targets": {"prod": {}}}`, `{"targets": {"prod": {"confirm": true}}}`} {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		cfg := writeConfig(t, config)
		state, file := t.TempDir(), filepath.Join(t.TempDir(), "change.plan")
		u := &undoTool{}
		run := func(in string, args ...string) (string, string, error) {
			t.Helper()
			return execute(t.Context(), state, u.systems(), strings.NewReader(in), append([]string{"--config", cfg}, args...)...)
		}
		publish := []string{"--target", "prod", "notes", "site", "publish"}

		_, errOut, err := run("", append(publish, "--dry-run")...)
		if err != nil || !strings.Contains(errOut, "note: "+sentence+"\n") {
			t.Errorf("dry run: %v\n%s", err, errOut)
		}
		if !strings.Contains(config, "confirm") {
			out, errOut, _ := run("no\n", append(publish, "--output", "json")...)
			if !strings.Contains(errOut, "    "+sentence+"\n") || !strings.Contains(out, `\n`+sentence+`"`) || strings.Contains(out, "note:") {
				t.Errorf("gate:\n%s\n%s", out, errOut)
			}
		}

		if _, _, err := run("", append(publish, "--plan", file)...); err != nil {
			t.Fatal(err)
		}
		show := func() string {
			t.Helper()
			out, errOut, err := run("", "plan", "show", file)
			if err != nil {
				t.Fatalf("plan show: %v\n%s", err, errOut)
			}
			return out
		}
		if out := show(); !strings.HasSuffix(out, "\n"+sentence+"\n") || strings.Count(out, "no undo") != 1 {
			t.Errorf("plan show:\n%s", out)
		}
		if out, _, err := run("", "plan", "show", file, "--output", "json"); err != nil || strings.Contains(out, "undo") {
			t.Errorf("plan show as json: %v\n%s", err, out)
		}
		// A plan this tool's steps no longer match is still shown.
		for _, change := range []*bool{&u.extra, &u.broken, &u.panics, &u.gone} {
			*change = true
			if out := show(); !strings.HasSuffix(out, "\ncan't tell which steps have no undo: this tool's steps differ from the plan's\n") {
				t.Errorf("plan show of a changed tool (%+v):\n%s", u, out)
			}
			*change = false
		}
	}
}

// An action with no undo at all says nothing in a dry run or a gate, and plan
// show says it once.
func TestActionWithoutAnyUndo(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, file := t.TempDir(), filepath.Join(t.TempDir(), "change.plan")
	u := &undoTool{none: true}
	run := func(in string, args ...string) (string, string) {
		out, errOut, _ := execute(t.Context(), state, u.systems(), strings.NewReader(in), args...)
		return out, errOut
	}
	for _, args := range [][]string{{"notes", "site", "publish", "--dry-run"}, {"notes", "site", "publish"}} {
		if out, errOut := run("no\n", args...); strings.Contains(out+errOut, "undo") {
			t.Errorf("%v:\n%s%s", args, out, errOut)
		}
	}
	run("", "notes", "site", "publish", "--plan", file)
	if out, _ := run("", "plan", "show", file); !strings.HasSuffix(out, "\nno step of notes site publish declares an undo\n") {
		t.Errorf("plan show:\n%s", out)
	}
}

// A run with --undo-on-failure says at its start what that would leave.
func TestUndoOnFailureSaysWhatItWouldLeave(t *testing.T) {
	for _, c := range []struct {
		none bool
		want string
	}{
		{false, "note: no undo is declared for send, found, tell: --undo-on-failure would leave what they change\n"},
		{true, "note: no step of notes site publish has an undo, so --undo-on-failure would undo nothing\n"},
	} {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		u := &undoTool{none: c.none}
		_, errOut, _ := execute(t.Context(), t.TempDir(), u.systems(), strings.NewReader("no\n"), "notes", "site", "publish", "--undo-on-failure")
		if !strings.HasPrefix(errOut, c.want) {
			t.Errorf("none=%v:\n%s", c.none, errOut)
		}
	}
}

// A revert, and its plan, say nothing of undos that are missing.
func TestRevertSaysNothingOfMissingUndos(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoC = true
	// One undo has an undo of its own, so the revert's steps hold one too.
	c.tool.manualUndo = engine.Undo(&fakeStep{name: "un-a"}, &fakeStep{name: "redo-a"})
	_, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--dry-run")
	if err != nil || !strings.Contains(errOut, "note: no undo is declared for c: --revert would leave what it changes\n") {
		t.Fatalf("dry run: %v\n%s", err, errOut)
	}
	id := c.ship()
	file := filepath.Join(t.TempDir(), "undo.plan")
	revert := []string{"--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "CHG-2 undo"}
	for _, args := range [][]string{append(revert, "--dry-run"), append(revert, "--plan", file), {"plan", "show", file}} {
		if out := c.mustRun(args...); strings.Contains(out, "would leave") || strings.Contains(out, "declares an undo") || strings.Contains(out, "can't tell") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}

// reader is a step whose check reads an output that an earlier step's apply
// would set. It says done with the error, so only the error can name it.
type reader struct{ fakeStep }

func (r *reader) Check(_ context.Context, env *engine.Env) (bool, error) {
	_, err := env.Output("make", "id")
	return true, err
}

// The steps the sentence names beyond the plain ones: one whose check fails for
// want of an output, one that is there only with the plan's own value, and one
// whose name holds a control character. A polling step is not named.
func TestStepsWithoutUndoEdges(t *testing.T) {
	systems := []System{{Name: "notes", Resources: []Resource{{Name: "site", Actions: []Action{{
		Name:   "publish",
		Params: []Param{{Name: "page"}},
		Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{
				&engine.Gate{StepName: "sign off", Plan: true},
				engine.Undo(&fakeStep{name: "make"}, &fakeStep{name: "unmake"}),
				&reader{fakeStep{name: "read"}},
				&fakeStep{name: "page " + v["page"]},
				&fakeStep{name: "bell\a"},
				engine.Limit(&fakeStep{name: "ready"}, engine.Limits{Poll: time.Second, Within: time.Minute}),
			}, nil
		},
	}}}}}}
	sentence := "no undo is declared for read, page home, " + printable.Line("bell\a") + ": --revert would leave what they change\n"
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, file := t.TempDir(), filepath.Join(t.TempDir(), "change.plan")
	run := func(in string, args ...string) (string, string) {
		t.Helper()
		out, errOut, _ := execute(t.Context(), state, systems, strings.NewReader(in), args...)
		return out, errOut
	}
	publish := []string{"notes", "site", "publish", "--page", "home"}

	if _, errOut := run("", append(publish, "--dry-run")...); !strings.Contains(errOut, "note: "+sentence) {
		t.Errorf("dry run:\n%q", errOut)
	}
	run("", append(publish, "--plan", file)...)
	if out, errOut := run("", "plan", "show", file); !strings.HasSuffix(out, "\n"+sentence) {
		t.Errorf("plan show:\n%q\n%s", out, errOut)
	}
	if _, errOut := run("no\n", publish...); !strings.Contains(errOut, "    "+sentence) {
		t.Errorf("gate:\n%q", errOut)
	}
}
