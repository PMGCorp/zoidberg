package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

const resumeHint = "to go on from there, run the same command with --resume"

// A failed or refused run says once that --resume goes on from there, and not
// where it wouldn't.
func TestAFailedRunSaysResume(t *testing.T) {
	tool := func(steps ...engine.Step) []System {
		return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Steps: steps}}}}}}
	}
	boom := func() *fakeStep { return &fakeStep{name: "x", applyErr: errors.New("boom")} }

	for name, systems := range map[string][]System{
		"a step fails":    tool(boom()),
		"a gate answered": tool(&engine.Gate{StepName: "go"}),
	} {
		_, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader("no\n"), "s", "r", "a")
		if err == nil || strings.Count(errOut, resumeHint) != 1 || !strings.Contains(err.Error(), resumeHint) {
			t.Errorf("%s: %v\n%s", name, err, errOut)
		}
	}

	if out, err := run(t, t.TempDir(), tool(&fakeStep{name: "x", checkErr: errors.New("boom")}), "s", "r", "a", "--dry-run"); err == nil || strings.Contains(out+err.Error(), resumeHint) {
		t.Errorf("dry run: %v\n%s", err, out)
	}
	// A question that couldn't be asked.
	if _, _, err := execute(t.Context(), t.TempDir(), tool(&engine.Gate{StepName: "go"}), strings.NewReader(""), "s", "r", "a", "--non-interactive"); err == nil || strings.Contains(err.Error(), resumeHint) {
		t.Errorf("can't ask: %v", err)
	}

	// A revert that stops at its question has no state of its own.
	c := newRevCtx(t)
	c.cfg = writeConfig(t, sureConfig)
	c.tool.c.applyErr = errors.New("boom")
	out, _, err := c.run("--target", "sure", "s", "r", "ship", "--yes", "--output", "json")
	wantCode(t, err, ExitFailed, resumeHint)
	c.in = "no\n"
	_, _, err = c.run("--target", "sure", "s", "r", "ship", "--revert", runIDOf(t, out))
	wantCode(t, err, ExitFailed, "not confirmed")
	if strings.Contains(err.Error(), resumeHint) {
		t.Errorf("declined revert: %v", err)
	}

	ft := newFleetTool()
	ft.apply = func(_ context.Context, target string) error {
		if target == "web-2" {
			return errors.New("boom")
		}
		return nil
	}
	out, errOut, err := fleetRun(t, ft, writeConfig(t, fleetTargets), t.TempDir(), nil, "--targets", "web-*")
	if err == nil || strings.Contains(out+errOut+err.Error(), resumeHint) {
		t.Errorf("fleet: %v\n%s\n%s", err, out, errOut)
	}
}

// What --undo-on-failure says about resuming isn't followed by a second line
// about it.
func TestUndoOnFailureSaysResumeOnce(t *testing.T) {
	c := newRevCtx(t)
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell them it is off"}
	c.tool.b.applyErr = errors.New("boom")
	_, _, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--undo-on-failure", "--non-interactive")
	if err == nil || strings.Contains(err.Error(), resumeHint) {
		t.Errorf("%v", err)
	}
}

func TestAPlanRefusalListsTheRunsItDoesntName(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	r2 := w.rollback("checkout", "v40")
	plan := filepath.Join(t.TempDir(), "plan.json")
	as(t, "alice")
	if _, errOut, err := w.revert(r1, "--plan", plan); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	as(t, "bob")
	if _, errOut, err := w.exec("", "plan", "approve", plan); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	r3 := w.rollback("checkout", "v39")
	_, _, err := w.exec("", "apply", plan, "--yes")
	wantCode(t, err, ExitPlanRefused, r3[:8])
	if strings.Contains(err.Error(), r2[:8]) {
		t.Errorf("the plan names run %s: %v", r2[:8], err)
	}
}

func TestRunsResultHelpListsEveryResult(t *testing.T) {
	out, err := run(t, t.TempDir(), newTree().systems, "runs", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range exportResults {
		if !strings.Contains(strings.Join(strings.Fields(out), " "), r) {
			t.Errorf("runs --help lacks %q:\n%s", r, out)
		}
	}
}
