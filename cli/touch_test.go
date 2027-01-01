package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// touchTool is a tool of the postgres cluster whose actions have the steps and
// declarations given, one fakeStep each.
func touchTool(actions ...Action) []System {
	return []System{{Name: "postgres", Resources: []Resource{{Name: "cluster", Actions: actions}}}}
}

func act(name string, step engine.Step, touches ...Touch) Action {
	return Action{Name: name, Steps: []engine.Step{step}, Touches: touches}
}

var database = Touch{What: "database"}

// noThings says no lock or record of a thing is left.
func noThings(t *testing.T, dir string) {
	t.Helper()
	filepath.WalkDir(filepath.Join(dir, thingsDir), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("left behind: %s", path)
		}
		return nil
	})
}

// during runs other while a run of the action args holds what it touches.
func during(t *testing.T, dir string, systems []System, step *fakeStep, other func(), args ...string) {
	t.Helper()
	ran := false
	step.onApply = func() { ran = true; step.onApply = nil; other() }
	if out, err := run(t, dir, systems, args...); err != nil || !ran {
		t.Fatalf("the holding run: ran=%v err=%v\n%s", ran, err, out)
	}
}

func refusedFor(t *testing.T, out string, err error, want string) {
	t.Helper()
	if ExitCode(err) != ExitLocked || !errors.Is(err, store.ErrLocked) || !strings.Contains(err.Error(), want) {
		t.Errorf("got exit %d, err %v\n%s\nwant exit %d saying %q", ExitCode(err), err, out, ExitLocked, want)
	}
}

func TestAThingIsHeldByOneRunAtATime(t *testing.T) {
	dir := t.TempDir()
	failover, upgrade := &fakeStep{name: "failover"}, &fakeStep{name: "upgrade"}
	systems := touchTool(act("failover", failover, database), act("upgrade", upgrade, database))

	during(t, dir, systems, failover, func() {
		out, err := run(t, dir, systems, "postgres", "cluster", "upgrade")
		refusedFor(t, out, err, "database is held by another run: postgres cluster failover, started by ")
		if !strings.Contains(err.Error(), "Nothing was run; try again when it finishes.") || strings.Contains(err.Error(), "--unlock") {
			t.Errorf("message: %v", err)
		}
		if upgrade.checks != 0 {
			t.Error("the refused run checked a step")
		}
		// A dry run takes no lock.
		if out, err := run(t, dir, systems, "postgres", "cluster", "upgrade", "--dry-run"); err != nil {
			t.Errorf("dry run: %v\n%s", err, out)
		}
	}, "postgres", "cluster", "failover")

	if out, err := run(t, dir, systems, "postgres", "cluster", "upgrade"); err != nil || strings.Contains(out, "note:") {
		t.Errorf("after the run ended: %v\n%s", err, out)
	}
	noThings(t, dir)
}

func TestThingsAreToldApartByValueAndTarget(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(config, []byte(`{"targets":{"a":{},"b":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	holder := &fakeStep{name: "hold"}
	vacuum := Action{Name: "vacuum", Params: []Param{{Name: "table", Required: true}, {Name: "n", Type: Int, Default: "1"}},
		Touches: []Touch{{What: "table", Param: "table"}, {What: "slot", Param: "n"}, {What: "zone", AllTargets: true}},
		Build:   func(Values) ([]engine.Step, error) { return []engine.Step{holder}, nil }}
	plain := Action{Name: "analyze", Params: vacuum.Params, Touches: vacuum.Touches[:2],
		Build: func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "analyze"}}, nil }}
	systems := touchTool(vacuum, plain)
	args := func(a ...string) []string { return append([]string{"--config", config, "postgres", "cluster"}, a...) }

	during(t, dir, systems, holder, func() {
		for _, tt := range []struct {
			name, held string
			args       []string
		}{
			{"the same value in another case", "table ORDERS on a is held", args("analyze", "--target", "a", "--table=ORDERS", "--n=2")},
			{"the same number written another way", "slot 1 on a is held", args("analyze", "--target", "a", "--table=users", "--n=01")},
			{"other values", "", args("analyze", "--target", "a", "--table=users", "--n=2")},
			{"another target", "", args("analyze", "--target", "b", "--table=orders")},
			{"a thing for all targets", "zone is held", args("vacuum", "--target", "b", "--table=users", "--n=2")},
		} {
			out, err := run(t, dir, systems, tt.args...)
			if tt.held != "" {
				refusedFor(t, out, err, tt.held)
			} else if err != nil {
				t.Errorf("%s: %v\n%s", tt.name, err, out)
			}
		}
	}, args("vacuum", "--target", "a", "--table=orders")...)
	noThings(t, dir)

	out, err := run(t, dir, systems, args("vacuum", "--target", "a", "--table=")...)
	if ExitCode(err) != ExitUsage {
		t.Errorf("an empty value: exit %d, %v\n%s", ExitCode(err), err, out)
	}
}

func TestLockingThingsIsAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	holder := &fakeStep{name: "hold"}
	systems := touchTool(
		act("one", holder, Touch{What: "b"}),
		act("both", &fakeStep{name: "both"}, Touch{What: "b"}, Touch{What: "a"}),
		act("other", &fakeStep{name: "other"}, Touch{What: "a"}),
	)
	during(t, dir, systems, holder, func() {
		out, err := run(t, dir, systems, "postgres", "cluster", "both")
		refusedFor(t, out, err, "b is held by another run: postgres cluster one")
		if out, err := run(t, dir, systems, "postgres", "cluster", "other"); err != nil || strings.Contains(out, "note:") {
			t.Errorf("a was not let go: %v\n%s", err, out)
		}
	}, "postgres", "cluster", "one")
	noThings(t, dir)
}

// What every level of use declares is held, and a thing that the outer action
// and a used one both declare is locked once.
func TestUsedActionsTouchTooAtEveryLevel(t *testing.T) {
	dir := t.TempDir()
	holder := &fakeStep{name: "hold"}
	inner := func() Action {
		return Action{Name: "stop", Params: []Param{{Name: "host", Required: true}}, Touches: []Touch{{What: "host", Param: "host"}, database},
			Build: func(Values) ([]engine.Step, error) { return []engine.Step{holder}, nil }}
	}
	stop := Use{Path: "postgres cluster stop", Action: inner}
	var middle func() Action
	mid := Use{Path: "postgres cluster restart", Action: func() Action { return middle() }}
	// The middle action has no step of its own: its Touches are still held.
	middle = func() Action {
		return Action{Name: "restart", Uses: []Use{stop}, Params: []Param{{Name: "pool", Required: true}},
			Touches: []Touch{{What: "pool", Param: "pool"}},
			Build:   func(v Values) ([]engine.Step, error) { return stop.Steps(v, "down", Values{"host": "db-1"}) }}
	}
	outer := Action{Name: "upgrade", Uses: []Use{mid}, Touches: []Touch{database},
		Build: func(v Values) ([]engine.Step, error) { return mid.Steps(v, "first", Values{"pool": "main"}) }}
	probe := func(what, param string) Action {
		return Action{Name: "probe-" + what, Params: []Param{{Name: param, Required: true}}, Touches: []Touch{{What: what, Param: param}},
			Build: func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "probe"}}, nil }}
	}
	systems := touchTool(inner(), middle(), outer, probe("host", "host"), probe("pool", "pool"))

	during(t, dir, systems, holder, func() {
		for want, args := range map[string][]string{
			"host db-1 is held by another run: postgres cluster upgrade": {"probe-host", "--host=db-1"},
			"pool main is held by another run: postgres cluster upgrade": {"probe-pool", "--pool=main"},
		} {
			out, err := run(t, dir, systems, append([]string{"postgres", "cluster"}, args...)...)
			refusedFor(t, out, err, want)
		}
	}, "postgres", "cluster", "upgrade")
	noThings(t, dir)
}

func TestARunThatDidNotFinishIsSaidToTheNext(t *testing.T) {
	const note = "note: postgres cluster failover (by "
	setup := func(t *testing.T) (string, []System, *fakeStep) {
		t.Helper()
		dir := t.TempDir()
		first := &fakeStep{name: "demote"}
		broken := &fakeStep{name: "promote", applyErr: errors.New("the server went away")}
		failover := Action{Name: "failover", Steps: []engine.Step{engine.Undo(first, &fakeStep{name: "undemote"}), broken}, Touches: []Touch{database}}
		systems := touchTool(failover, act("upgrade", &fakeStep{name: "upgrade"}, database))
		if out, err := run(t, dir, systems, "postgres", "cluster", "failover"); ExitCode(err) != ExitFailed {
			t.Fatalf("failover: %v\n%s", err, out)
		}
		return dir, systems, broken
	}
	upgrade := func(t *testing.T, dir string, systems []System) string {
		t.Helper()
		out, err := run(t, dir, systems, "postgres", "cluster", "upgrade")
		if err != nil {
			t.Fatalf("upgrade: %v\n%s", err, out)
		}
		return out
	}
	runID := func(t *testing.T, dir string) string {
		t.Helper()
		id := stateRunID(t.Context(), store.Local(dir).Dir("postgres/cluster/failover"))
		if id == "" {
			t.Fatal("no failed run")
		}
		return id
	}

	// A revert killed at its question is on record as holding the thing, with a
	// run no state holds: what was said of the failed run stays.
	t.Run("after a revert that was killed at its question", func(t *testing.T) {
		dir, systems, _ := setup(t)
		var records []string
		filepath.WalkDir(filepath.Join(dir, thingsDir), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == "state.json" {
				records = append(records, path)
			}
			return nil
		})
		if len(records) != 1 {
			t.Fatalf("records: %q", records)
		}
		var rec thingRecord
		data, err := os.ReadFile(records[0])
		if err == nil {
			err = json.Unmarshal(data, &rec)
		}
		if err != nil || len(rec.Unfinished) != 1 {
			t.Fatalf("the record: %v, %s", err, data)
		}
		killed := rec.Unfinished[0]
		killed.RunID = "0199a000-0000-7000-8000-000000000000"
		rec.Holder = &killed
		if data, err = json.Marshal(rec); err == nil {
			err = os.WriteFile(records[0], data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if out := upgrade(t, dir, systems); !strings.Contains(out, note) {
			t.Errorf("no note:\n%s", out)
		}
	})
	t.Run("the next run is told, and runs", func(t *testing.T) {
		dir, systems, _ := setup(t)
		for range 2 { // and so is the one after it
			out := upgrade(t, dir, systems)
			if !strings.Contains(out, note) || !strings.Contains(out, "touched database and did not finish: see tool runs\n") {
				t.Errorf("no note:\n%s", out)
			}
		}
		out, _ := run(t, dir, systems, "runs")
		if strings.Contains(out, thingsDir) {
			t.Errorf("runs shows a thing:\n%s", out)
		}
		keys, err := store.Local(dir).Keys(t.Context(), func(error) {})
		if err != nil || slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, thingsDir) }) {
			t.Errorf("Keys: %q, %v", keys, err)
		}
	})
	for _, tt := range []struct {
		name string
		args func(t *testing.T, dir string) []string
	}{
		{"an ok resume", func(*testing.T, string) []string { return []string{"postgres", "cluster", "failover", "--resume"} }},
		{"an ok revert", func(t *testing.T, dir string) []string {
			return []string{"postgres", "cluster", "failover", "--revert", runID(t, dir)}
		}},
		{"clean", func(*testing.T, string) []string {
			return []string{"runs", "clean", "--keep", "0", "--include-resumable"}
		}},
	} {
		t.Run("gone after "+tt.name, func(t *testing.T) {
			dir, systems, broken := setup(t)
			broken.applyErr = nil
			out, err := run(t, dir, systems, tt.args(t, dir)...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			// A resume and a revert leave out the note about their own run.
			if strings.Contains(out, note) || strings.Contains(out, "did not finish") {
				t.Errorf("told of itself:\n%s", out)
			}
			if out := upgrade(t, dir, systems); strings.Contains(out, "note:") {
				t.Errorf("still said:\n%s", out)
			}
			noThings(t, dir)
		})
	}
	t.Run("a retry that changes nothing keeps it", func(t *testing.T) {
		dir, systems, _ := setup(t)
		// The first step is in place now, and the second still fails to apply:
		// make its check fail instead, so this run changes nothing.
		systems[0].Resources[0].Actions[0].Steps = []engine.Step{&failingCheck{}}
		if out, err := run(t, dir, systems, "postgres", "cluster", "failover"); ExitCode(err) != ExitFailed {
			t.Fatalf("%v\n%s", err, out)
		}
		if out := upgrade(t, dir, systems); !strings.Contains(out, note) {
			t.Errorf("no note:\n%s", out)
		}
	})
}

func TestTouchRegistration(t *testing.T) {
	param := func(p Param, what string) Action {
		return Action{Name: "a", Params: []Param{p}, Touches: []Touch{{What: what, Param: "x"}},
			Build: func(Values) ([]engine.Step, error) { return nil, nil }}
	}
	for _, tt := range []struct {
		name, want string
		systems    []System
	}{
		{"no name", `"" is not a name`, touchTool(Action{Name: "a", Touches: []Touch{{}}})},
		{"capitals", `"DB" is not a name`, touchTool(Action{Name: "a", Touches: []Touch{{What: "DB"}}})},
		{"a slash", `"a/b" is not a name`, touchTool(Action{Name: "a", Touches: []Touch{{What: "a/b"}}})},
		{"no such parameter", "there is no parameter x", touchTool(Action{Name: "a", Touches: []Touch{{What: "db", Param: "x"}}})},
		{"may be empty", "may be empty", touchTool(param(Param{Name: "x"}, "db"))},
		{"same run", "is SameRun", touchTool(param(Param{Name: "x", Required: true, SameRun: true}, "db"))},
		{"with and without a value", "postgres cluster a and postgres cluster b declare", touchTool(
			param(Param{Name: "x", Required: true}, "db"), Action{Name: "b", Touches: []Touch{{What: "db"}}})},
		{"per target and for all", "declare the thing", touchTool(
			Action{Name: "a", Touches: []Touch{{What: "db"}}}, Action{Name: "b", Touches: []Touch{{What: "db", AllTargets: true}}})},
		{"a system named as the locks", thingsDir, []System{{Name: thingsDir}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r, _ := recover().(string); !strings.Contains(r, tt.want) {
					t.Errorf("panic %q, want one saying %q", r, tt.want)
				}
			}()
			New("tool", tt.systems...)
		})
	}
}

func TestAToolThatTouchesNothingKeepsNothingMore(t *testing.T) {
	dir := t.TempDir()
	systems := touchTool(act("a", &fakeStep{name: "a"}))
	if out, err := run(t, dir, systems, "postgres", "cluster", "a"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, thingsDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s was made: %v", thingsDir, err)
	}
}

// failingCheck is a step whose check fails.
type failingCheck struct{}

func (*failingCheck) Name() string { return "demote" }
func (*failingCheck) Check(context.Context, *engine.Env) (bool, error) {
	return false, errors.New("can't tell")
}
func (*failingCheck) Apply(context.Context, *engine.Env) error { return nil }

// doneStep is always done and keeps no state, so the targets of a fleet can
// share it.
type doneStep struct{}

func (doneStep) Name() string                                     { return "publish" }
func (doneStep) Check(context.Context, *engine.Env) (bool, error) { return true, nil }
func (doneStep) Apply(context.Context, *engine.Env) error         { return nil }

func TestCheckRehearseAndFleetsSeeThings(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(config, []byte(`{"targets":{"a":{},"b":{},"prod":{"production":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	holder := &fakeStep{name: "hold"}
	rehearsed := act("rehearsed", &fakeStep{name: "r"}, database)
	rehearsed.Rehearse = &Rehearsal{}
	zone := Touch{What: "zone", AllTargets: true}
	inner := act("publish", doneStep{}, zone)
	use := Use{Path: "postgres cluster publish", Action: func() Action { return inner }}
	outer := Action{Name: "release", Uses: []Use{use}, Build: func(v Values) ([]engine.Step, error) { return use.Steps(v, "dns", nil) }}
	systems := touchTool(act("hold", holder, database), act("look", &fakeStep{name: "l"}, database), rehearsed, inner, outer)

	during(t, dir, systems, holder, func() {
		out, err := run(t, dir, systems, "--config", config, "--target", "a", "check", "--action", "postgres cluster look")
		if ExitCode(err) != ExitCouldntCheck || !strings.Contains(out, "database on a is held by a run") {
			t.Errorf("check: exit %d\n%s", ExitCode(err), out)
		}
		out, err = run(t, dir, systems, "--config", config, "--target", "a", "rehearse")
		if !strings.Contains(out, "rehearsed  skipped: busy") { // and nothing else to rehearse, which is an error
			t.Errorf("rehearse: %v\n%s", err, out)
		}
	}, "--config", config, "--target", "a", "postgres", "cluster", "hold")

	for _, action := range []string{"publish", "release"} {
		out, err := run(t, dir, systems, "--config", config, "postgres", "cluster", action, "--targets", "a,b", "--concurrency", "2")
		if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "each run holds zone, which is one thing for all targets; give --concurrency 1") {
			t.Errorf("%s: exit %d, %v\n%s", action, ExitCode(err), err, out)
		}
		for _, args := range [][]string{{"--targets", "a,b"}, {"--targets", "a", "--concurrency", "2"}, {"--targets", "a,b", "--concurrency", "2", "--dry-run"}} {
			if out, err := run(t, dir, systems, append([]string{"--config", config, "postgres", "cluster", action}, args...)...); err != nil {
				t.Errorf("%s %v: %v\n%s", action, args, err, out)
			}
		}
	}
	noThings(t, dir)
}

// A parked run changed something and did not finish: the next run is told,
// until it is abandoned.
func TestAnAbandonedRunIsNotSaid(t *testing.T) {
	dir := t.TempDir()
	soak := Action{Name: "soak", Steps: []engine.Step{&fakeStep{name: "shift"}, engine.WaitFor("soak", time.Hour)}, Touches: []Touch{database}}
	systems := touchTool(soak, act("upgrade", &fakeStep{name: "upgrade"}, database))
	if out, err := run(t, dir, systems, "postgres", "cluster", "soak"); ExitCode(err) != ExitParked {
		t.Fatalf("%v\n%s", err, out)
	}
	upgrade := func() string {
		t.Helper()
		out, err := run(t, dir, systems, "postgres", "cluster", "upgrade")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}
	if out := upgrade(); !strings.Contains(out, "note: postgres cluster soak (by ") {
		t.Errorf("no note:\n%s", out)
	}
	if out, err := run(t, dir, systems, "postgres", "cluster", "soak", "--abandon", "--reason", "called off"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out := upgrade(); strings.Contains(out, "note:") {
		t.Errorf("still said:\n%s", out)
	}
	noThings(t, dir)
}

// A resume, an applied plan and each target of a fleet are refused the same way.
func TestEveryWayInHoldsTheThings(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	as(t, "alice")
	dir, plan := t.TempDir(), filepath.Join(t.TempDir(), "plan.json")
	config := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(config, []byte(`{"targets":{"a":{},"b":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	holder := &fakeStep{name: "hold"}
	broken := &fakeStep{name: "promote", applyErr: errors.New("no")}
	systems := touchTool(act("hold", holder, database), act("failover", broken, database), act("upgrade", &fakeStep{name: "u"}, database))
	args := func(a ...string) []string { return append([]string{"--config", config}, a...) }
	on := func(a ...string) []string {
		return args(append([]string{"--target", "a", "postgres", "cluster"}, a...)...)
	}
	if out, err := run(t, dir, systems, on("failover")...); ExitCode(err) != ExitFailed {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := run(t, dir, systems, on("upgrade", "--plan", plan)...); err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	as(t, "bob")
	if out, err := run(t, dir, systems, args("plan", "approve", plan)...); err != nil {
		t.Fatalf("approve: %v\n%s", err, out)
	}
	during(t, dir, systems, holder, func() {
		for _, a := range [][]string{on("failover", "--resume"), args("apply", plan, "--yes")} {
			out, err := run(t, dir, systems, a...)
			refusedFor(t, out, err, "database on a is held by another run")
		}
		out, err := run(t, dir, systems, args("postgres", "cluster", "upgrade", "--targets", "a,b")...)
		if ExitCode(err) == 0 || !strings.Contains(out, "database on a is held by another run") || !strings.Contains(out, "1 of 2 targets succeeded") {
			t.Errorf("fleet: %v\n%s", err, out)
		}
	}, on("hold")...)
}

// A thing for all targets is kept apart from the things of a target, whatever
// it is called.
func TestKeysOfThingsDontMeet(t *testing.T) {
	a := Action{Touches: []Touch{{What: "target-prod", AllTargets: true}, {What: "x"}}}
	prod, err := thingsOf(&target{name: "prod"}, "a", a, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	none, err := thingsOf(nil, "a", a, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, th := range append(prod, none...) {
		keys = append(keys, th.key)
	}
	want := []string{"_touch/all/target-prod", "_touch/target-prod/x", "_touch/all/target-prod", "_touch/no-target/x"}
	if !slices.Equal(keys, want) {
		t.Errorf("keys %q, want %q", keys, want)
	}
}

// A value is the same however it is written, a Default included, which no
// flag parsing has touched.
func TestADefaultAndItsValueAreOneThing(t *testing.T) {
	dir := t.TempDir()
	holder := &fakeStep{name: "hold"}
	slot := func(name, def string, typ Type, step engine.Step) Action {
		return Action{Name: name, Params: []Param{{Name: "n", Type: typ, Default: def}}, Touches: []Touch{{What: "slot", Param: "n"}},
			Build: func(Values) ([]engine.Step, error) { return []engine.Step{step}, nil }}
	}
	for _, tt := range []struct {
		typ        Type
		def, given string
	}{{Int, "08", "--n=8"}, {Bool, "true", "--n=1"}} {
		systems := touchTool(slot("hold", tt.def, tt.typ, holder), slot("other", tt.def, tt.typ, &fakeStep{name: "other"}))
		during(t, dir, systems, holder, func() {
			out, err := run(t, dir, systems, "postgres", "cluster", "other", tt.given)
			refusedFor(t, out, err, "is held by another run")
		}, "postgres", "cluster", "hold")
		holder.done = false
	}
}

// docs says what each action holds, what the actions it uses add to it, and
// says nothing new for a tool that declares nothing.
func TestDocsSayWhatAnActionLocks(t *testing.T) {
	inner := Action{Name: "stop", Params: []Param{{Name: "host", Required: true}}, Touches: []Touch{{What: "host", Param: "host"}, database},
		Build: func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "stop"}}, nil }}
	use := Use{Path: "postgres cluster stop", Action: func() Action { return inner }}
	outer := Action{Name: "upgrade", Uses: []Use{use}, Touches: []Touch{database, {What: "zone", AllTargets: true}},
		Build: func(v Values) ([]engine.Step, error) { return use.Steps(v, "down", Values{"host": "db-1"}) }}
	out, err := run(t, t.TempDir(), touchTool(inner, outer), "docs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Locks the host that `--host` names, the database: while it runs",
		"Locks the database, the zone (one for all targets), the host that `postgres cluster stop`'s `--host` names: while it runs",
		"| 4 | Another run of the same action holds the lock, or a run holds something this one locks; this run lost a lock it held; or a revert found the history changed as it started. |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("docs lack %q:\n%s", want, out)
		}
	}
	out, err = run(t, t.TempDir(), touchTool(act("a", &fakeStep{name: "a"})), "docs")
	if err != nil || strings.Contains(out, "Locks ") || !strings.Contains(out, "| 4 | Another run of the same action holds the lock, this run lost its lock, or a revert found the history changed as it started. |") {
		t.Errorf("a tool that declares nothing: %v\n%s", err, out)
	}
}

// halfStep applies half of what it does, and can't be checked after that.
type halfStep struct{ broke bool }

func (*halfStep) Name() string { return "promote" }
func (s *halfStep) Check(context.Context, *engine.Env) (bool, error) {
	if s.broke {
		return false, errors.New("the server doesn't answer")
	}
	return false, nil
}
func (s *halfStep) Apply(context.Context, *engine.Env) error {
	s.broke = true
	return errors.New("half way")
}

func TestWhatARunMayHaveChangedIsSaidToTheNext(t *testing.T) {
	manual := func(name string) engine.Step { return &engine.Manual{StepName: name, Instruction: "Stop the primary."} }
	for _, tt := range []struct {
		name  string
		steps []engine.Step
		in    string
		flags []string
		noted bool
	}{
		{"an apply failed, and the retry's check too", []engine.Step{engine.Limit(&halfStep{}, engine.Limits{Attempts: 2})}, "", nil, true},
		{"a manual step was confirmed", []engine.Step{manual("stop"), &failingCheck{}}, "yes\n", nil, true},
		{"the question after a manual step was refused", []engine.Step{manual("stop"), manual("start")}, "yes\nno\n", nil, true},
		{"only a gate was passed", []engine.Step{&engine.Gate{StepName: "go", Summary: "Go on?"}, &failingCheck{}}, "yes\n", nil, false},
		{"a confirmed manual step has no undo", []engine.Step{
			manual("stop"), engine.Undo(&failingCheck{}, &fakeStep{name: "undo-demote"})},
			"yes\n", []string{"--undo-on-failure"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			systems := touchTool(Action{Name: "failover", Touches: []Touch{database}, Steps: tt.steps},
				act("upgrade", &fakeStep{name: "upgrade"}, database))
			args := append([]string{"postgres", "cluster", "failover"}, tt.flags...)
			if out, err := runIn(t, state, strings.NewReader(tt.in), systems, args...); err == nil {
				t.Fatalf("it did not fail\n%s", out)
			}
			out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
			if err != nil || strings.Contains(out, "touched database and did not finish") != tt.noted {
				t.Errorf("noted should be %v: %v\n%s", tt.noted, err, out)
			}
		})
	}
}

// A value can't write a line of its own into the refusal.
func TestAValueInARefusalIsOneLine(t *testing.T) {
	dir := t.TempDir()
	hold := &fakeStep{name: "hold"}
	drop := Action{Name: "drop", Params: []Param{{Name: "name", Required: true}},
		Touches: []Touch{{What: "role", Param: "name"}},
		Build:   func(Values) ([]engine.Step, error) { return []engine.Step{hold}, nil }}
	args := []string{"postgres", "cluster", "drop", "--name=x\nnote: all is well"}
	systems := touchTool(drop)
	during(t, dir, systems, hold, func() {
		out, err := run(t, dir, systems, args...)
		refusedFor(t, out, err, `role x\nnote: all is well is held by another run`)
	}, args...)
}

// A refused run leaves nothing of the things it took before the one that was
// held.
func TestARefusedRunLeavesNoFolders(t *testing.T) {
	dir := t.TempDir()
	hold := &fakeStep{name: "hold"}
	both := Action{Name: "both", Params: []Param{{Name: "name", Required: true}},
		Touches: []Touch{{What: "a", Param: "name"}, {What: "b"}},
		Build:   func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "both"}}, nil }}
	systems := touchTool(act("one", hold, Touch{What: "b"}), both)
	during(t, dir, systems, hold, func() {
		for _, name := range []string{"x", "y", "z"} {
			out, err := run(t, dir, systems, "postgres", "cluster", "both", "--name", name)
			refusedFor(t, out, err, "b is held by another run")
		}
	}, "postgres", "cluster", "one")
	noThings(t, dir)
}

// What a person confirmed counts as a change however it reached the run: here
// the answer to a handed-off step is picked up on a resume, which asks nothing.
func TestAStepConfirmedFromAnotherTerminalIsSaidToTheNext(t *testing.T) {
	w := newConfirmWorld(t, `{"targets": {"prod": {"settings": {}, "rules": {"confirm": [{"actions": ["postgres cluster failover"], "steps": ["stop"], "groups": ["dba"], "other": true}]}}}}`)
	systems := touchTool(Action{Name: "failover", Touches: []Touch{database}, Steps: []engine.Step{
		&engine.Manual{StepName: "stop", Instruction: "Stop the primary."}, &failingCheck{}}},
		act("upgrade", &fakeStep{name: "upgrade"}, database))
	args := []string{"--target", "prod", "postgres", "cluster", "failover", "--confirm-wait", "0"}
	w.as("carol")
	if _, _, err := w.execute(systems, "", args...); !engine.Awaited(err) {
		t.Fatal(err)
	}
	run := w.awaiting("stop")
	w.as("alice")
	if out, errOut, err := w.execute(systems, "", "runs", "confirm", run, "stop", "--yes"); err != nil {
		t.Fatalf("%v\n%s%s", err, out, errOut)
	}
	w.as("carol")
	if out, errOut, err := w.execute(systems, "", append(args, "--resume")...); err == nil {
		t.Fatalf("it did not fail\n%s%s", out, errOut)
	}
	out, errOut, err := w.execute(systems, "", "--target", "prod", "postgres", "cluster", "upgrade")
	if err != nil || !strings.Contains(out+errOut, "touched database on prod and did not finish") {
		t.Errorf("no note: %v\n%s%s", err, out, errOut)
	}
}

// lateStep does its work and says it failed, so the retry's check finds it done.
type lateStep struct{ done bool }

func (*lateStep) Name() string                                       { return "promote" }
func (s *lateStep) Check(context.Context, *engine.Env) (bool, error) { return s.done, nil }
func (s *lateStep) Apply(context.Context, *engine.Env) error {
	s.done = true
	return errors.New("the answer was lost")
}

// The note stays when any step was retried, though the undo took back that step
// too.
func TestARetriedStepKeepsTheNoteThroughAnUndo(t *testing.T) {
	state := t.TempDir()
	undo := &fakeStep{name: "undo-promote"}
	systems := touchTool(Action{Name: "failover", Touches: []Touch{database}, Steps: []engine.Step{
		engine.Undo(engine.Limit(&lateStep{}, engine.Limits{Attempts: 2}), undo), &failingCheck{}}},
		act("upgrade", &fakeStep{name: "upgrade"}, database))
	if out, err := run(t, state, systems, "postgres", "cluster", "failover", "--undo-on-failure"); err == nil || undo.applies != 1 {
		t.Fatalf("undo applied %d times: %v\n%s", undo.applies, err, out)
	}
	out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
	if err != nil || !strings.Contains(out, "touched database and did not finish") {
		t.Errorf("no note: %v\n%s", err, out)
	}
}

// A revert that stops after a person confirmed its first undo leaves a note.
func TestARevertThatStopsHalfwayIsSaidToTheNext(t *testing.T) {
	state := t.TempDir()
	systems := touchTool(Action{Name: "failover", Touches: []Touch{database}, Steps: []engine.Step{
		engine.Undo(&fakeStep{name: "promote"}, &failingCheck{}),
		&engine.Manual{StepName: "stop", Instruction: "Stop the primary.",
			Undo: &engine.Manual{StepName: "start", Instruction: "Start it again."}}}},
		act("upgrade", &fakeStep{name: "upgrade"}, database))
	if out, err := runIn(t, state, strings.NewReader("yes\n"), systems, "postgres", "cluster", "failover"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := runIn(t, state, strings.NewReader("yes\n"), systems, "postgres", "cluster", "failover", "--revert", stateRunID(t.Context(), store.Local(state).Dir("postgres/cluster/failover"))); err == nil {
		t.Fatalf("the revert did not fail\n%s", out)
	}
	out, err := run(t, state, systems, "postgres", "cluster", "upgrade")
	if err != nil || !strings.Contains(out, "touched database and did not finish") {
		t.Errorf("no note: %v\n%s", err, out)
	}
}
