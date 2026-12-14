package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// A run that release v0.21.0 started and that failed at its second step still
// resumes on this release. The README promises it; this is the test that
// fails if a change to the state file or the audit log stops it.
//
// testdata/v0.21.0-failed-run is what a tool built with v0.21.0 left in its
// state directory after `tool db users create` failed at "grant":
// state.json and audit.jsonl, with the user's name replaced by "ops".
// It was made by a tool of three steps, create-role, grant (which failed) and
// notify, with no version. Do not regenerate it with a newer release: the
// point is that an old release wrote it.
func TestARunV0_21_0StartedResumesOnThisRelease(t *testing.T) {
	dir := t.TempDir()
	const rel = "db/users/create"
	for _, f := range []string{"state.json", "audit.jsonl"} {
		b, err := os.ReadFile(filepath.Join("testdata", "v0.21.0-failed-run", rel, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const runID = "74e6ce14-45fe-400b-afe5-79402677173f"

	createRole := &fakeStep{name: "create-role"}
	grant := &fakeStep{name: "grant"}
	notify := &fakeStep{name: "notify"}
	systems := []System{{Name: "db", Resources: []Resource{{Name: "users", Actions: []Action{
		{Name: "create", Steps: []engine.Step{createRole, grant, notify}},
	}}}}}

	// The step the old run completed is not checked or applied again; the
	// one that failed, and the one after it, run.
	out, err := run(t, dir, systems, "db", "users", "create", "--resume")
	if err != nil {
		t.Fatalf("resume of a v0.21.0 run: %v\n%s", err, out)
	}
	if createRole.checks != 0 || createRole.applies != 0 {
		t.Errorf("create-role was completed by the old run: checks=%d applies=%d, want 0/0", createRole.checks, createRole.applies)
	}
	if grant.applies != 1 || notify.applies != 1 {
		t.Errorf("grant applies=%d, notify applies=%d, want 1/1", grant.applies, notify.applies)
	}
	if want := "resumed     create-role\napplied     grant\napplied     notify\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}

	// The same run goes on in the same audit log, and it ends ok.
	b, err := os.ReadFile(filepath.Join(dir, rel, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), runID); n != 4+5 {
		t.Errorf("audit lines for the run = %d, want the 4 the old release wrote and 5 more (start, create-role resumed, grant, notify, end):\n%s", n, b)
	}
	runs, err := run(t, dir, systems, "runs", "--output", "json")
	if err != nil {
		t.Fatalf("runs: %v\n%s", err, runs)
	}
	if !strings.Contains(runs, runID) || !strings.Contains(runs, `"result":"ok"`) || strings.Contains(runs, "skipped a line") {
		t.Errorf("runs says:\n%s", runs)
	}
}
