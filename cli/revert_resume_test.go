package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

// The command runs show prints for a stopped revert continues that revert.
func TestTheResumeCommandOfAStoppedRevert(t *testing.T) {
	c := newRevCtx(t)
	id := runIDOf(t, c.mustRun("s", "r", "ship", "--host", "h1", "--output", "json"))
	c.tool.ub.applyErr = errors.New("boom")
	out, _, err := c.run("s", "r", "ship", "--host", "h1", "--revert", id, "--output", "json")
	if ExitCode(err) != ExitFailed {
		t.Fatalf("the revert didn't stop: %v", err)
	}
	revert := runIDOf(t, out)
	for _, output := range []string{"text", "markdown"} {
		if show := c.mustRun("runs", "show", revert, "--output", output); !strings.Contains(show, "--revert "+id+" --resume") {
			t.Errorf("runs show --output %s:\n%s", output, show)
		}
	}
	_, hint, ok := strings.Cut(c.mustRun("runs", "show", revert), "continue it with: ")
	if !ok {
		t.Fatal("no hint")
	}
	hint, _, _ = strings.Cut(hint, "\n")
	c.tool.ub.applyErr = nil
	words := shellWords(t, hint)
	if out, errOut, err := execute(t.Context(), c.state, c.tool.systems(), strings.NewReader(""), words[1:]...); err != nil || c.tool.ub.applies != 2 || c.tool.ua.applies != 1 {
		t.Errorf("hint %s: %v\n%s%s", hint, err, out, errOut)
	}
}

// A new run over a parked revert is told how to continue the revert, not a run.
func TestARunOverAParkedRevert(t *testing.T) {
	c := newRevCtx(t)
	c.tool.manualUndo = engine.Limit(&fakeStep{name: "un-a", noEffect: true}, engine.Limits{Poll: time.Hour, Within: 48 * time.Hour, Park: true})
	id := runIDOf(t, c.mustRun("s", "r", "ship", "--host", "h1", "--output", "json"))
	if _, _, err := c.run("s", "r", "ship", "--host", "h1", "--revert", id); ExitCode(err) != ExitParked {
		t.Fatalf("the revert didn't park: %v", err)
	}
	_, _, err := c.run("s", "r", "ship", "--host", "h1")
	if err == nil {
		t.Fatal("a run started over a parked revert")
	}
	msg := err.Error()
	if !strings.Contains(msg, "a revert of run "+short(id)) || !strings.Contains(msg, "--revert "+short(id)+" --resume") || strings.Contains(msg, "undo what it changed") {
		t.Errorf("message: %s", msg)
	}
}
