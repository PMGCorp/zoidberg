package cli

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

// shipFailingAtB runs the action on prod until b fails, and returns the run's ID.
func (c *revCtx) shipFailingAtB() (id, errOut string) {
	c.t.Helper()
	c.tool.b.applyErr = errors.New("boom")
	out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--output", "json")
	if ExitCode(err) != ExitFailed {
		c.t.Fatalf("ship: %v\n%s\n%s", err, out, errOut)
	}
	return runIDOf(c.t, out), errOut
}

func (c *revCtx) markDone(step, reason string, extra ...string) (string, string, error) {
	c.t.Helper()
	args := []string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done", step}
	if reason != "" {
		args = append(args, "--reason", reason)
	}
	return c.run(append(args, extra...)...)
}

// A step that failed, done by hand: the run goes on at the next step without checking or applying it, and
// runs show, the change record and the events say who marked it and why.
func TestMarkDoneContinuesAtTheNextStep(t *testing.T) {
	c := newRevCtx(t)
	id, errOut := c.shipFailingAtB()
	if strings.Contains(errOut, "--mark-done") {
		t.Errorf("the first failure stays as it was:\n%s", errOut)
	}
	// A resume that fails at the step again: the person is trying to go on, so the hint is there.
	_, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again")
	if ExitCode(err) != ExitFailed || !strings.Contains(errOut, `if you fixed step "b" by hand, run the same command with --resume --mark-done b --reason`) {
		t.Errorf("a resume that failed again gets no hint: %v\n%s", err, errOut)
	}
	c.tool.b.applyErr = nil // the check still can't see the fix: an ordinary resume would apply b again
	bBefore := c.tool.b.applies
	out, errOut, err := c.markDone("b", "CHG-2 fixed in the console", "--output", "json")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if c.tool.b.applies != bBefore || c.tool.c.applies != 1 {
		t.Errorf("b applies %d (want %d: not again), c applies %d (want 1)", c.tool.b.applies, bBefore, c.tool.c.applies)
	}
	var marked *engine.Event
	for line := range strings.Lines(out) {
		var e engine.Event
		if err := json.Unmarshal([]byte(line), &e); err == nil && e.Result == engine.MarkedDone {
			marked = &e
		}
	}
	if marked == nil || marked.Step != "b" || marked.MarkedBy == "" || marked.Reason != "CHG-2 fixed in the console" {
		t.Errorf("the step event: %+v\n%s", marked, out)
	}
	show := c.mustRun("runs", "show", id)
	if !strings.Contains(show, "marked-done b (by hand, by ") || !strings.Contains(show, "): CHG-2 fixed in the console") {
		t.Errorf("runs show:\n%s", show)
	}
	md := c.mustRun("runs", "show", id, "--output", "markdown")
	if !strings.Contains(md, "marked done by hand by `") || !strings.Contains(md, "CHG-2 fixed in the console") {
		t.Errorf("the change record:\n%s", md)
	}
}

// The mark is refused, with a message that says what to do, and nothing runs, when it is not allowed.
func TestMarkDoneRefusals(t *testing.T) {
	c := newRevCtx(t)
	id, _ := c.shipFailingAtB()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"without --resume":      {[]string{"--target", "prod", "s", "r", "ship", "--mark-done", "b", "--reason", "x"}, "--mark-done only applies with --resume"},
		"without --reason":      {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done", "b"}, "--mark-done needs --reason"},
		"with --revert":         {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--revert", id, "--mark-done", "b", "--reason", "x"}, "not for a revert"},
		"a later step":          {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done", "c", "--reason", "x"}, `stopped at step "b"`},
		"with --targets":        {[]string{"--targets", "prod", "s", "r", "ship", "--resume", "--fleet", "f", "--mark-done", "b", "--reason", "x"}, "--targets can't be used with --mark-done"},
		"--targets, blank":      {[]string{"--targets", "prod", "s", "r", "ship", "--resume", "--fleet", "f", "--mark-done=", "--reason", "x"}, "--mark-done needs the name of the step"},
		"--targets, blank step": {[]string{"--targets", "prod", "s", "r", "ship", "--resume", "--fleet", "f", "--mark-done", " ", "--reason", "x"}, "--mark-done needs the name of the step"},
		"an unknown step":       {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done", "zz", "--reason", "x"}, `stopped at step "b"`},
		"a blank step":          {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done", " ", "--reason", "x"}, "--mark-done needs the name of the step"},
		"an empty step":         {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done=", "--reason", "x"}, "--mark-done needs the name of the step"},
		"whitespace reason":     {[]string{"--target", "prod", "s", "r", "ship", "--resume", "--mark-done", "b", "--reason", "  "}, "--mark-done needs --reason"},
	} {
		t.Run(name, func(t *testing.T) {
			before := c.tool.c.applies
			_, _, err := c.run(tc.args...)
			if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("exit %d, error %v, want exit 2 saying %q", ExitCode(err), err, tc.want)
			}
			if c.tool.c.applies != before {
				t.Error("the run went on after a refusal")
			}
		})
	}
	// The run is still there to resume the ordinary way.
	c.tool.b.applyErr = nil
	if _, _, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "x"); err != nil {
		t.Errorf("a plain resume after the refusals: %v", err)
	}
}

// A person's answer is the only way past a manual step: it can't be marked done, gets no hint, and the steps
// after a marked one still ask.
func TestMarkDoneDoesNotGoRoundAManualStep(t *testing.T) {
	c := newRevCtx(t)
	c.tool.askBeforeC = true
	_, _, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--non-interactive")
	if ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("ship: %v", err)
	}
	_, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again", "--non-interactive")
	if ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("resume: %v", err)
	}
	if strings.Contains(errOut, "--mark-done") {
		t.Errorf("a manual step that needs a person gets the hint:\n%s", errOut)
	}
	_, _, err = c.markDone("tell", "x")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "a manual step") {
		t.Errorf("marking the manual step: exit %d, %v", ExitCode(err), err)
	}
	if show := c.mustRun("runs", "show", latestRun(t, c.state, c.tool.systems())); strings.Contains(show, "--mark-done") {
		t.Errorf("runs show gives the hint for a person's step:\n%s", show)
	}
	// A failed step before the manual one: the mark goes on, and the manual step still asks.
	d := newRevCtx(t)
	d.tool.askBeforeC = true
	d.tool.b.applyErr = errors.New("boom")
	d.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--non-interactive")
	_, _, err = d.markDone("b", "fixed", "--non-interactive")
	if ExitCode(err) != ExitNeedsPerson || d.tool.c.applies != 0 {
		t.Errorf("after the mark the manual step must still ask: exit %d, c applies %d", ExitCode(err), d.tool.c.applies)
	}
}

// A revert doesn't undo what an operator did by hand, and says so; an undo after a failure says so too.
func TestRevertSaysWhichStepsWereMarkedDone(t *testing.T) {
	c := newRevCtx(t)
	id, _ := c.shipFailingAtB()
	c.tool.b.applyErr = nil
	c.mustRun("--target", "prod", "s", "r", "ship", "--resume", "--mark-done", "b", "--reason", "CHG-2 by hand")
	out, errOut, err := c.undo(id)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(errOut, `note: step "b" was marked done by hand in run `+short(id)+", so its undo is not run") {
		t.Errorf("no note:\n%s", errOut)
	}
	if c.tool.ub.applies != 0 || c.tool.ub.checks != 0 {
		t.Error("the undo of the marked step ran")
	}
	if !strings.Contains(out, "undo c") || !strings.Contains(out, "undo a") {
		t.Errorf("the steps the run did change are undone:\n%s", out)
	}
}

// The target's webhook hears that a step was marked, by whom, and why.
func TestMarkDoneInTheWebhook(t *testing.T) {
	c := newRevCtx(t)
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	c.tool.b.applyErr = errors.New("boom")
	if _, _, err := c.run("--target", "hooked", "s", "r", "ship", "--output", "json"); ExitCode(err) != ExitFailed {
		t.Fatal(err)
	}
	c.tool.b.applyErr = nil
	c.mustRun("--target", "hooked", "s", "r", "ship", "--resume", "--mark-done", "b", "--reason", "CHG-2 by hand")
	var start *runMessage
	for _, m := range hook.got() {
		if m.Event == "start" && m.MarkedDone != "" {
			start = &m
		}
	}
	if start == nil || start.MarkedDone != "b" || start.Reason != "CHG-2 by hand" || !strings.Contains(start.Text, "marking step b done by hand") {
		t.Errorf("messages: %+v", hook.got())
	}
	// A resume that marks nothing says nothing of it.
	for _, m := range hook.got()[:2] {
		if m.MarkedDone != "" {
			t.Errorf("the first run's message: %+v", m)
		}
	}
}

// The apply of a plan stopped at a step: the step can be marked, and the plan is used up when the run finishes.
func TestMarkDoneInAPlansApply(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.tool.c.applyErr = errors.New("boom")
	if _, _, err := p.run("apply", p.plan); ExitCode(err) != ExitFailed {
		t.Fatalf("failed apply: %v", err)
	}
	p.tool.c.applyErr = nil
	_, _, err := p.run("apply", p.plan, "--resume", "--mark-done", "c")
	wantCode(t, err, ExitUsage, "--mark-done needs --reason")
	// A blank step name is refused here too, not read as a plain resume that applies c again.
	for _, blank := range []string{"--mark-done= ", "--mark-done="} {
		_, _, err = p.run("apply", p.plan, "--resume", blank, "--reason", "x")
		wantCode(t, err, ExitUsage, "--mark-done needs the name of the step")
	}
	_, _, err = p.run("apply", p.plan, "--resume", "--mark-done", " ", "--reason", "x")
	wantCode(t, err, ExitUsage, "--mark-done needs the name of the step")
	if p.tool.c.applies != 1 {
		t.Errorf("c applies = %d after the refusals, want 1", p.tool.c.applies)
	}
	out := p.mustRun("apply", p.plan, "--resume", "--mark-done", "c", "--reason", "CHG-9 done by hand")
	// c's apply ran once, in the run that failed, and not again.
	if !strings.Contains(out, "marked-done c (by hand, by "+engine.Operator()+": CHG-9 done by hand)") || p.tool.c.applies != 1 {
		t.Errorf("apply:\n%s\nc applies %d", out, p.tool.c.applies)
	}
	if p.read().Applied == nil {
		t.Error("the plan wasn't marked applied")
	}
	// The marked line itself carries the plan, as every line of a plan's run does.
	var marked string
	for line := range strings.SplitSeq(readAudits(t, p.state), "\n") {
		if strings.Contains(line, `"result":"marked-done"`) {
			marked = line
		}
	}
	if !strings.Contains(marked, `"plan":{"id":"`) || !strings.Contains(marked, `"marked_by":`) || !strings.Contains(marked, `"reason":"CHG-9 done by hand"`) {
		t.Errorf("the marked line: %q", marked)
	}
}

// The webhook shows the step marked the way the text output shows it: an invisible or reordering character is
// an escape, so a chat reads what is there.
func TestMarkDoneInTheWebhookIsEscaped(t *testing.T) {
	m := runMessage{MarkedDone: "up\u202eload"}.forPeople()
	if m.MarkedDone != `up\u202eload` {
		t.Errorf("marked_done = %q", m.MarkedDone)
	}
}

// The hint belongs to a run that can be marked: not to one undone on failure, nor to a revert that failed.
func TestMarkDoneHintOnlyWhereAMarkIsAllowed(t *testing.T) {
	c := newRevCtx(t)
	c.shipFailingAtB()
	_, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again", "--undo-on-failure")
	if ExitCode(err) != ExitFailed || strings.Contains(errOut, "--mark-done") {
		t.Errorf("a run that is undone on failure can't be resumed, so no hint: exit %d\n%s", ExitCode(err), errOut)
	}
	d := newRevCtx(t)
	id := d.ship()
	d.tool.ub.applyErr = errors.New("boom")
	_, errOut, err = d.undo(id)
	if ExitCode(err) != ExitFailed || strings.Contains(errOut, "--mark-done") {
		t.Errorf("a revert's steps can't be marked: exit %d\n%s", ExitCode(err), errOut)
	}
	_, errOut, err = d.run("--target", "prod", "s", "r", "ship", "--revert", id, "--resume", "--reason", "CHG-2 undo again")
	if ExitCode(err) != ExitFailed || strings.Contains(errOut, "--mark-done") {
		t.Errorf("a revert that fails again can't have a step marked: exit %d\n%s", ExitCode(err), errOut)
	}
	if show := d.mustRun("runs", "show", latestRun(t, d.state, d.tool.systems())); !strings.Contains(show, "continue it with") || strings.Contains(show, "--mark-done") {
		t.Errorf("runs show of the failed revert:\n%s", show)
	}
}

// When a run that marked a step fails and is undone, the undo says it doesn't undo the marked step.
func TestUndoOnFailureSaysWhichStepsWereMarkedDone(t *testing.T) {
	c := newRevCtx(t)
	c.shipFailingAtB()
	c.tool.b.applyErr = nil
	c.tool.c.applyErr = errors.New("boom")
	_, errOut, err := c.markDone("b", "CHG-2 by hand", "--undo-on-failure")
	if ExitCode(err) != ExitFailed || !strings.Contains(errOut, `step "b" was marked done by hand in run `) || strings.Contains(errOut, "undoing it failed") {
		t.Errorf("exit %d\n%s", ExitCode(err), errOut)
	}
	if c.tool.ua.applies != 1 || c.tool.ub.applies != 0 {
		t.Errorf("the undo of a ran once (%d) and of the marked b not at all (%d)", c.tool.ua.applies, c.tool.ub.applies)
	}
}
