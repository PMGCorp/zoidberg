package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

// testdata/v0.28.3-failed-nested-run is what a tool built with v0.28.3 left
// after `tool db cluster upgrade` failed: upgrade uses restart, which uses
// stop, whose second step ("halt") failed. The user's name is replaced by
// "ops". Actions that say what they touch since then must still resume it.
func TestARunV0_28_3StartedResumesWithThingsDeclared(t *testing.T) {
	dir := t.TempDir()
	const rel = "db/cluster/upgrade"
	for _, f := range []string{"state.json", "audit.jsonl"} {
		b, err := os.ReadFile(filepath.Join("testdata", "v0.28.3-failed-nested-run", rel, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	drain, halt := &fakeStep{name: "drain", done: true}, &fakeStep{name: "halt"}
	stop := Use{Path: "db cluster stop", Action: func() Action {
		return Action{Name: "stop", Params: []Param{{Name: "host", Required: true}}, Touches: []Touch{{What: "host", Param: "host"}},
			Build: func(Values) ([]engine.Step, error) { return []engine.Step{drain, halt}, nil }}
	}}
	restart := Use{Path: "db cluster restart", Action: func() Action {
		return Action{Name: "restart", Uses: []Use{stop}, Params: []Param{{Name: "pool", Required: true}}, Touches: []Touch{{What: "pool", Param: "pool"}},
			Build: func(v Values) ([]engine.Step, error) { return stop.Steps(v, "down", Values{"host": "db-1"}) }}
	}}
	var held []string
	halt.onApply = func() {
		things, err := os.ReadDir(filepath.Join(dir, thingsDir, "no-target"))
		if err != nil {
			t.Error(err)
		}
		for _, e := range things {
			held = append(held, e.Name())
		}
	}
	systems := []System{{Name: "db", Resources: []Resource{{Name: "cluster", Actions: []Action{stop.Action(), restart.Action(),
		{Name: "upgrade", Uses: []Use{restart}, Touches: []Touch{database},
			Build: func(v Values) ([]engine.Step, error) { return restart.Steps(v, "first", Values{"pool": "main"}) }}}}}}}
	out, err := run(t, dir, systems, "db", "cluster", "upgrade", "--resume")
	if err != nil {
		t.Fatalf("resume of a v0.28.3 run: %v\n%s", err, out)
	}
	if drain.applies != 0 || halt.applies != 1 {
		t.Errorf("drain %d, halt %d applies, want 0 and 1\n%s", drain.applies, halt.applies, out)
	}
	if len(held) != 3 {
		t.Errorf("held %q, want database, host and pool", held)
	}
}
