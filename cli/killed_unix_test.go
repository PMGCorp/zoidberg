//go:build unix

package cli

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/testchild"
)

// killedInApply re-runs this test binary as the tool, and kills it (SIGKILL)
// while the apply of step b runs; first runs while it still does. It returns the
// run's ID. When a is done already, the run changed nothing before b.
func (c *revCtx) killedInApply(aDone bool, first func(id string)) string {
	t := c.t
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledRunChild$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_KILLED_CHILD=1", "ZOIDBERG_STATE_DIR="+c.state, "ZOIDBERG_CONFIG="+c.cfg,
		fmt.Sprintf("ZOIDBERG_A_DONE=%t", aDone))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	var out strings.Builder
	for lines := bufio.NewScanner(stdout); lines.Scan(); {
		if lines.Text() != "in the apply of b" {
			out.WriteString(lines.Text() + "\n")
			continue
		}
		id := runIDOf(t, out.String())
		if first != nil {
			first(id)
		}
		return id
	}
	t.Fatalf("the tool ended before the apply of b:\n%s", out.String())
	return ""
}

func TestKilledRunChild(t *testing.T) {
	if os.Getenv("ZOIDBERG_KILLED_CHILD") != "1" {
		t.Skip("run by the tests of a killed run")
	}
	testchild.ExitWithParent()
	rt := newRevTool()
	rt.a.done = os.Getenv("ZOIDBERG_A_DONE") == "true"
	rt.b.onApply = func() {
		fmt.Println("in the apply of b")
		time.Sleep(time.Minute)
	}
	root := New("tool", rt.systems()...)
	root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"),
		"--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--output", "json"})
	root.Execute()
	os.Exit(1) // reached only if it wasn't killed
}

// A run killed in the middle of an apply: the revert names that step, whether or
// not it has anything to undo, and while the run is still going it says so and
// stops at the lock.
func TestRevertOfARunKilledInAnApply(t *testing.T) {
	const stopped = `note: step "b" was in progress when the run stopped, with no end recorded, and may have changed something; a revert doesn't undo it: check it by hand`
	const running = `note: the run is in progress, and step "b" may have changed something`
	for _, aDone := range []bool{false, true} {
		t.Run(fmt.Sprintf("a done already=%t", aDone), func(t *testing.T) {
			c := newRevCtx(t)
			id := c.killedInApply(aDone, func(id string) {
				out, errOut, err := c.undo(id, "--dry-run")
				if err != nil || !strings.Contains(errOut, running) || strings.Contains(out+errOut, "no end recorded") {
					t.Errorf("dry run while it runs: %v\n%s\n%s", err, out, errOut)
				}
				out, errOut, err = c.undo(id)
				if ExitCode(err) != ExitLocked || !strings.Contains(err.Error(), "on target prod is in progress") || c.tool.ua.applies != 0 {
					t.Errorf("revert while it runs: exit %d: %v\n%s\n%s", ExitCode(err), err, out, errOut)
				}
			})
			// The kill left the run with no end line.
			for _, extra := range [][]string{{"--dry-run"}, nil} {
				out, errOut, err := c.undo(id, extra...)
				all := out + errOut
				want := "undoing run " + id
				if aDone {
					want = "run " + id + " has no finished step to undo"
				}
				if err != nil || !strings.Contains(all, want) || !strings.Contains(errOut, stopped) || strings.Contains(all, "changed nothing") {
					t.Errorf("revert %v: %v\n%s", extra, err, all)
				}
			}
			if applies := c.tool.ua.applies; applies != map[bool]int{false: 1, true: 0}[aDone] {
				t.Errorf("a was undone %d times", applies)
			}
		})
	}
}

// A resume of a killed run finds the step done: the run may have done it, and a
// revert doesn't undo it.
func TestRevertAfterAResumeFindsTheKilledStepDone(t *testing.T) {
	const found = `note: a resume found step "b" done, which the run may have done itself; a revert doesn't undo it: check it by hand`
	c := newRevCtx(t)
	id := c.killedInApply(false, nil)
	c.tool.a.done, c.tool.b.done = true, true
	c.mustRun("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again")
	out, errOut, err := c.undo(id)
	if err != nil || !strings.Contains(errOut, found) || strings.Contains(errOut, "in progress") {
		t.Errorf("revert: %v\n%s\n%s", err, out, errOut)
	}
	if c.tool.uc.applies != 1 || c.tool.ub.applies != 0 || c.tool.ua.applies != 1 {
		t.Errorf("undone c %d, b %d, a %d", c.tool.uc.applies, c.tool.ub.applies, c.tool.ua.applies)
	}
}

// The same, when the resume goes on to fail and --undo-on-failure undoes it.
func TestUndoOnFailureNamesAStepOfAKilledRun(t *testing.T) {
	c := newRevCtx(t)
	c.killedInApply(false, nil)
	c.tool.a.done, c.tool.b.done = true, true
	c.tool.c.applyErr = fmt.Errorf("boom")
	out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--undo-on-failure", "--reason", "CHG-1 again")
	if ExitCode(err) != ExitFailed || c.tool.ua.applies != 1 || !strings.Contains(errOut, `note: a resume found step "b" done`) {
		t.Errorf("exit %d, a undone %d times: %v\n%s\n%s", ExitCode(err), c.tool.ua.applies, err, out, errOut)
	}
}

// A resume that fails at the step the kill stopped at, without applying it,
// leaves that step named as the kill's. With other steps in the tool by then,
// the revert still says it can't tell.
func TestRevertAfterAResumeFailsAtTheKilledStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changed bool
		want    string
	}{
		{"same steps", false, `note: step "b" was in progress when the run stopped`},
		{"other steps", true, "so which step was in progress can't be told"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRevCtx(t)
			id := c.killedInApply(false, nil)
			c.tool.a.done, c.tool.b.checkErr = true, fmt.Errorf("can't connect")
			if out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again"); ExitCode(err) != ExitFailed {
				t.Fatalf("%v\n%s\n%s", err, out, errOut)
			}
			c.tool.askBeforeC = tc.changed
			out, errOut, err := c.undo(id, "--dry-run")
			if err != nil || !strings.Contains(errOut, tc.want) || strings.Contains(errOut, "b failed in that run") {
				t.Errorf("%v\n%s\n%s", err, out, errOut)
			}
		})
	}
}

// A step a resume never applied isn't said to have failed and maybe changed
// something because an invocation before it was killed.
func TestRevertAfterAKillDoesNotBlameALaterStep(t *testing.T) {
	c := newRevCtx(t)
	id := c.killedInApply(false, nil)
	c.tool.a.done, c.tool.c.checkErr = true, fmt.Errorf("can't connect")
	if out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again"); ExitCode(err) != ExitFailed {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	out, errOut, err := c.undo(id, "--dry-run")
	if err != nil || strings.Contains(errOut, "failed in that run") || c.tool.b.applies != 1 {
		t.Errorf("b applied %d times: %v\n%s\n%s", c.tool.b.applies, err, out, errOut)
	}
}
