package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

// A found value that moves between the plan and the run doesn't make the plan
// stale, and the plan file holds no field for it.
func TestAFoundValueThatMovesDoesNotMakeAPlanStale(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	p.tool.b.found = "1 of 3"
	as(t, "alice")
	out := p.makePlan()
	if !strings.Contains(out, "would-apply b\n    expected ready, found 1 of 3\n") {
		t.Errorf("plan:\n%s", out)
	}
	data, err := os.ReadFile(p.plan)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(data); strings.Contains(s, "found") || strings.Contains(s, "expected") {
		t.Errorf("the plan file holds the words:\n%s", s)
	}
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.tool.b.found = "2 of 3"
	p.mustRun("apply", p.plan)
	if p.tool.b.applies != 1 {
		t.Errorf("b applied %d times", p.tool.b.applies)
	}
}

// The refused step of an approved plan keeps its exit code and says what moved.
func TestARefusedPlanStepSaysWhatItFound(t *testing.T) {
	p := newPctx(t, planConfig)
	p.tool.a.done = false
	p.tool.b.done = true
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.tool.a.onApply = func() { p.tool.b.done, p.tool.b.found = false, "gone" }
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, `step "b": check: this step would change something the approved plan did not: expected ready, found gone`)
}

func TestRunsShowAndCheckSayWhatWasFound(t *testing.T) {
	dir := t.TempDir()
	parks := func() []System {
		step := engine.Limit(&fakeStep{name: "soak", found: "2"}, engine.Limits{Poll: 3600e9, Within: 7200e9, Park: true})
		return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "ship", Steps: []engine.Step{step}},
			{Name: "fix", Steps: []engine.Step{&fakeStep{name: "roll", found: "1", noEffect: true}}},
		}}}}}
	}
	if _, err := run(t, dir, parks(), "s", "r", "ship"); ExitCode(err) != ExitParked {
		t.Fatalf("ship: %v", err)
	}
	if _, err := run(t, dir, parks(), "s", "r", "fix"); err == nil {
		t.Fatal("fix: no error")
	}
	out, err := run(t, dir, parks(), "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	runs := jsonRuns(t, out)
	if len(runs) != 2 {
		t.Fatalf("runs:\n%s", out)
	}
	for _, r := range runs {
		want := ": expected ready, found 2"
		if r.Action == "s r fix" {
			want = "applied, but its check still says not done: expected ready, found 1"
		}
		shown, err := run(t, dir, parks(), "runs", "show", r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(shown, want) || strings.Count(shown, "expected ready") != 1 {
			t.Errorf("runs show of %s:\n%s", r.Action, shown)
		}
	}

	out, _, err = check(t, t.TempDir(), parks(), "--action", "s r fix", "--output", "json")
	wantExit(t, err, ExitWouldChange)
	if !strings.Contains(out, `"expected":"ready","found":"1"`) {
		t.Errorf("check:\n%s", out)
	}
}

// History written before steps could say what they found reads as it did.
func TestAnOldHistoryShowsNoWords(t *testing.T) {
	dir := t.TempDir()
	const rel = "db/cluster/upgrade"
	b, err := os.ReadFile(filepath.Join("testdata", "v0.28.3-failed-nested-run", rel, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, rel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel, "audit.jsonl"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	systems := []System{{Name: "db", Resources: []Resource{{Name: "cluster", Actions: []Action{
		{Name: "upgrade", Steps: []engine.Step{&fakeStep{name: "halt"}}},
	}}}}}
	out, err := run(t, dir, systems, "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	runs := jsonRuns(t, out)
	if len(runs) != 1 {
		t.Fatalf("runs:\n%s", out)
	}
	shown, err := run(t, dir, systems, "runs", "show", runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shown, "halt") || strings.Contains(shown, "expected") || strings.Contains(shown, "found") {
		t.Errorf("runs show:\n%s", shown)
	}
}

// targetStep is never done, and says which target its check looked at.
type targetStep struct{}

func (targetStep) Name() string                             { return "look" }
func (targetStep) Apply(context.Context, *engine.Env) error { return nil }

func (targetStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	env.Expected("ready", env.Target())
	return false, nil
}

// Targets that run at once each say what their own check found.
func TestEachTargetOfAFleetSaysItsOwnWords(t *testing.T) {
	ft := newFleetTool()
	ft.extra = []engine.Step{targetStep{}}
	out, errOut, err := fleetRun(t, ft, writeConfig(t, fleetTargets), t.TempDir(), nil, "--targets", "*", "--concurrency", "4", "--reason", "x")
	if err == nil {
		t.Fatalf("no error:\n%s", out)
	}
	for _, n := range []string{"web-1", "web-2", "web-3", "db-1"} {
		var line string
		for l := range strings.Lines(errOut) {
			if strings.HasPrefix(l, n+" ") && strings.Contains(l, "expected ready") {
				line += l
			}
		}
		if !strings.HasSuffix(line, "expected ready, found "+n+"\n") || strings.Count(line, "found ") != 1 {
			t.Errorf("%s: %q\n%s\n%s", n, line, out, errOut)
		}
	}
}
