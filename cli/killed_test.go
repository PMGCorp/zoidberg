package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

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
	const lost = "note: the run stopped with no end recorded, and this tool's steps have changed since, so which step was in progress can't be told"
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
