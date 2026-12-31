package cli

import (
	"strings"
	"testing"
)

const earlyNote = "note: c (would-skip) was judged before the steps above ran, so the run may do it\n"

// A step a dry run would skip after a step that would apply was checked before
// that change was made, and the dry run says so, once.
func TestDryRunNotesASkipJudgedEarly(t *testing.T) {
	dry := func(c *revCtx, args ...string) string {
		t.Helper()
		_, errOut, err := c.run(append([]string{"--target", "prod", "s", "r", "ship", "--dry-run"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return errOut
	}
	c := newRevCtx(t)
	c.tool.c.done = true
	if got := dry(c); strings.Count(got, earlyNote) != 1 {
		t.Errorf("stderr:\n%s", got)
	}
	_, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--dry-run", "--exit-code")
	wantCode(t, err, ExitWouldChange, "")
	if !strings.Contains(errOut, earlyNote) {
		t.Errorf("stderr:\n%s", errOut)
	}

	// Skipped above what would apply, nothing to apply, nothing to skip, and a
	// real run: no note.
	for name, done := range map[string][3]bool{"first skipped": {true, false, false}, "all done": {true, true, true}, "none done": {}} {
		c := newRevCtx(t)
		c.tool.a.done, c.tool.b.done, c.tool.c.done = done[0], done[1], done[2]
		if got := dry(c); strings.Contains(got, "judged before") {
			t.Errorf("%s:\n%s", name, got)
		}
	}
	c = newRevCtx(t)
	c.tool.c.done = true
	if got := c.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship"); strings.Contains(got, "judged before") {
		t.Errorf("a real run:\n%s", got)
	}
}

// A fleet says it once, not once a target.
func TestFleetDryRunNotesASkipJudgedEarlyOnce(t *testing.T) {
	c := newRevCtx(t)
	c.cfg = writeConfig(t, `{"targets": {"web-1": {"settings": {"host": "a"}}, "web-2": {"settings": {"host": "b"}}}}`)
	c.tool.c.done = true
	_, errOut, err := c.run("s", "r", "ship", "--targets", "web-1,web-2", "--dry-run")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if strings.Count(errOut, "judged before") != 1 || !strings.Contains(errOut, earlyNote) {
		t.Errorf("stderr:\n%s", errOut)
	}
}
