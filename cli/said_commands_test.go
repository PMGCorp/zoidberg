package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

// --abandon needs --reason, so no parked message names it without one.
func TestAParkedMessageNamesAbandonWithItsReason(t *testing.T) {
	yes := []bool{false, true}
	for _, reverts := range []string{"", "0f3a9c21-run"} {
		for _, fresh := range yes {
			for _, undoing := range yes {
				for _, planned := range yes {
					for _, fromPlan := range yes {
						p := &engine.ParkedError{RunID: "7b1d44e0-run", Step: "soak", Due: time.Unix(0, 0), Fresh: fresh}
						msg := parkedMessage("tool", "s r soak", p, reverts, undoing, demands{plan: planned}, fromPlan)
						if strings.Count(msg, "--abandon") != strings.Count(msg, "--abandon --reason WHY") {
							t.Errorf("reverts %q, fresh %t, undoing %t, planned %t: %s", reverts, fresh, undoing, planned, msg)
						}
					}
				}
			}
		}
	}
}

// Every command printed for a run that stopped is one the target's rules let
// through: it is taken as printed, with FILE and WHY filled in, and run.
func TestAPrintedCommandGoesThroughUnderEveryRule(t *testing.T) {
	printed := map[string]*regexp.Regexp{
		"runs show":                    regexp.MustCompile(`(?m)^continue it with: tool (.+)$`),
		"an undo that failed, by hand": regexp.MustCompile(`continue the undo with (--revert \S+ --resume(?: --reason WHY)?)`),
		"an undo that failed, planned": regexp.MustCompile(`continue the undo with (--revert \S+ --plan FILE(?: --reason WHY)?), have`),
	}
	for _, rules := range []string{
		"",
		`, "confirm": true`,
		`, "require_reason": true`,
		`, "require_plan": true`,
		`, "require_reason": true, "require_plan": true`,
		`, "require_reason": true, "confirm": true`,
		`, "require_plan": true, "confirm": true`,
		`, "require_reason": true, "require_plan": true, "confirm": true`,
		// A standard change needs no plan, and neither does its undo.
		`, "require_plan": true, "standard": ["s r ship"]`,
		`, "require_plan": true, "require_reason": true, "confirm": true, "standard": ["s r ship"]`,
	} {
		plans := strings.Contains(rules, "require_plan") && !strings.Contains(rules, "standard")
		for _, undone := range []bool{false, true} {
			t.Run(fmt.Sprintf("undone %t%s", undone, rules), func(t *testing.T) {
				as(t, "alice")
				p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}`+rules+`}}}`)
				p.tool.a.done = false
				undoA := &fakeStep{name: "un-a"}
				if undone {
					undoA.applyErr = errors.New("undo boom")
				}
				tool := p.tool.systems()
				build := tool[0].Resources[0].Actions[0].Build
				tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
					steps, err := build(v)
					steps[0] = engine.Undo(steps[0], undoA)
					steps[1] = engine.Undo(steps[1], &fakeStep{name: "un-b"})
					return steps, err
				}
				run := func(args ...string) (string, string, error) {
					t.Helper()
					return execute(t.Context(), p.state, tool, strings.NewReader("yes\n"), append([]string{"--config", p.cfg}, args...)...)
				}
				must := func(args ...string) string {
					t.Helper()
					out, errOut, err := run(args...)
					if err != nil {
						t.Fatalf("%q: %v\n%s\n%s", args, err, out, errOut)
					}
					return out
				}
				ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}
				approved := func(args ...string) string {
					t.Helper()
					file := filepath.Join(t.TempDir(), "x.plan")
					must(append(args, "--plan", file)...)
					as(t, "bob")
					must("plan", "approve", file)
					as(t, "alice")
					return file
				}
				first := slices.Clone(ship)
				if plans {
					first = []string{"apply", approved(slices.Clone(ship)...)}
				}
				if undone {
					first = append(first, "--undo-on-failure")
				}
				p.tool.c.applyErr = errors.New("boom")
				_, _, err := run(first...)
				wantCode(t, err, ExitFailed, "boom")
				p.tool.c.applyErr, undoA.applyErr = nil, nil

				way := "runs show"
				said := ""
				if undone {
					way, said = "an undo that failed, by hand", err.Error()
					if plans {
						way = "an undo that failed, planned"
					}
				} else {
					id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(must("runs", "--output", "json"))[1]
					said = must("runs", "show", id)
				}
				m := printed[way].FindStringSubmatch(said)
				if m == nil {
					t.Fatalf("no command (%s) in %s", way, said)
				}
				words := strings.Fields(strings.Replace(m[1], "WHY", "CHG-2", 1))
				if i := slices.Index(words, "FILE"); i >= 0 {
					switch {
					case way == "runs show":
						words[i] = first[1]
						must(words...)
					default:
						// A plan of the undo, approved and applied.
						must("apply", approved(append(slices.Clone(ship[:5]), slices.Delete(words, i-1, i+1)...)...))
					}
				} else {
					if undone {
						words = append(slices.Clone(ship), words...)
					}
					must(words...)
				}
				if undone {
					if undoA.applies != 2 {
						t.Errorf("undo a: %d applies, want 2", undoA.applies)
					}
				} else if p.tool.c.applies != 2 {
					t.Errorf("c: %d applies, want 2", p.tool.c.applies)
				}
			})
		}
	}
}

// A revert that has nobody to ask says how to go on, and that goes through.
func TestARevertWithNobodyToAskSaysHowToGoOn(t *testing.T) {
	as(t, "alice")
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_plan": true, "confirm": true}}}`)
	p.tool.a.done = false
	tool := p.tool.systems()
	build := tool[0].Resources[0].Actions[0].Build
	tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
		steps, err := build(v)
		steps[0] = engine.Undo(steps[0], &fakeStep{name: "un-a"})
		steps[1] = engine.Undo(steps[1], &engine.Manual{StepName: "tell", Instruction: "tell them"})
		return steps, err
	}
	run := func(args ...string) error {
		t.Helper()
		_, _, err := execute(t.Context(), p.state, tool, strings.NewReader("yes\n"), append([]string{"--config", p.cfg}, args...)...)
		return err
	}
	ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}
	approved := func(args ...string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "x.plan")
		if err := run(append(args, "--plan", file)...); err != nil {
			t.Fatal(err)
		}
		as(t, "bob")
		if err := run("plan", "approve", file); err != nil {
			t.Fatal(err)
		}
		as(t, "alice")
		return file
	}
	p.tool.c.applyErr = errors.New("boom")
	wantCode(t, run("apply", approved(ship...)), ExitFailed, "boom")
	data := p.mustRun("runs", "--output", "json")
	id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(data)[1]
	revert := []string{"apply", approved(append(slices.Clone(ship), "--revert", id)...)}

	for _, c := range []struct {
		args []string
		hint string
	}{
		{append(slices.Clone(revert), "--yes", "--non-interactive"), "to go on from there, run the same command with --resume from a terminal, without --non-interactive"},
		{append(slices.Clone(revert), "--resume", "--non-interactive"), "to go on from there, run the same command again from a terminal, without --non-interactive"},
	} {
		err := run(c.args...)
		wantCode(t, err, ExitNeedsPerson, "needs a person")
		if e, ok := errors.AsType[*exitError](err); !ok || e.hint != c.hint {
			t.Errorf("%q: %v", c.args, err)
		}
	}
	if err := run(append(revert, "--resume")...); err != nil {
		t.Fatal(err)
	}
}

// A step renamed since a run is not said to have no undo.
func TestARevertSaysAStepIsGone(t *testing.T) {
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}}}}`)
	p.tool.a.done = false
	ub := &fakeStep{name: "un-b", applyErr: errors.New("undo boom")}
	renamed := false
	tool := p.tool.systems()
	build := tool[0].Resources[0].Actions[0].Build
	tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
		if renamed {
			p.tool.a.name = "a2"
		}
		steps, err := build(v)
		steps[0] = engine.Undo(steps[0], &fakeStep{name: "un-a"})
		steps[1] = engine.Undo(steps[1], ub)
		return steps, err
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		out, errOut, err := execute(t.Context(), p.state, tool, strings.NewReader(""), append([]string{"--config", p.cfg}, args...)...)
		return out + errOut, err
	}
	p.tool.c.applyErr = errors.New("boom")
	_, err := run("--target", "prod", "s", "r", "ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "continue the undo with")
	id := regexp.MustCompile(`continue the undo with --revert (\S+) --resume`).FindStringSubmatch(err.Error())[1]
	renamed, ub.applyErr = true, nil

	out, err := run("--target", "prod", "s", "r", "ship", "--revert", id, "--resume")
	const why = "the action has no step of this name now"
	wantCode(t, err, ExitFailed, "can't be undone: "+why+": a")
	if !strings.Contains(out, "undo a ("+why+")") || strings.Contains(out, "it has no undo") {
		t.Errorf("out = %s", out)
	}
	// And the change record of the revert, which is the newest run.
	shown, err := run("runs", "show", regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(p.mustRun("runs", "--output", "json"))[1], "--output", "md")
	if err != nil || !strings.Contains(shown, "not undone: "+why) {
		t.Errorf("runs show: %v\n%s", err, shown)
	}
}

// With the state of a plan's run gone, apply names no --resume: it is refused.
func TestAPlanWithItsStateGoneAsksForANewOne(t *testing.T) {
	as(t, "alice")
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_plan": true}}}`)
	p.tool.a.done = false
	p.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--plan", p.plan)
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	as(t, "alice")
	p.tool.c.applyErr = errors.New("boom")
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitFailed, "boom")

	var found []string
	err = filepath.WalkDir(p.state, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "state.json" {
			found = append(found, path)
		}
		return err
	})
	if err != nil || len(found) != 1 {
		t.Fatalf("state files: %q, %v", found, err)
	}
	// A state that can't be read is not gone: the run can still be resumed.
	if err := os.Chmod(found[0], 0); err != nil {
		t.Fatal(err)
	}
	_, _, err = p.run("apply", p.plan)
	if err == nil || strings.Contains(err.Error(), "is gone") {
		t.Errorf("unreadable: %v", err)
	}
	// Nor is a run that this history doesn't have: it ran somewhere else.
	_, _, err = execute(t.Context(), t.TempDir(), p.tool.systems(), strings.NewReader(""), "--config", p.cfg, "apply", p.plan)
	if err != nil && strings.Contains(err.Error(), "is gone") {
		t.Errorf("another history: %v", err)
	}
	if err := os.Remove(found[0]); err != nil {
		t.Fatal(err)
	}
	_, _, err = p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "the state of that run is gone, so it can't be resumed; make a new plan")
	if strings.Contains(err.Error(), "--resume") {
		t.Error(err)
	}
}

// The --resume a parked message names is taken as printed.
func TestTheResumeOfAParkedMessageGoesThrough(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("req", "soak", "--reason", "CHG-1")
	soak := []string{"--target", "req", "s", "r", "soak"}
	_, _, err := c.run(append(soak, "--reason", "CHG-1")...)
	m := regexp.MustCompile(`continue it with (--resume[^,]*),`).FindStringSubmatch(fmt.Sprint(err))
	if m == nil {
		t.Fatal(err)
	}
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")
	if _, _, err := c.run(append(soak, strings.Fields(strings.Replace(m[1], "WHY", "CHG-2", 1))...)...); err != nil {
		t.Fatalf("%s: %v", m[1], err)
	}
}

// A fleet that can't start a target over an unfinished run says how to resume
// that run, and that goes through.
func TestAFleetsResumeOfAnotherRunGoesThrough(t *testing.T) {
	// Plain names: a test's name is in the paths the command prints.
	for name, rules := range map[string]string{"plain": "", "reason": `"require_reason": true`, "plan": `"require_plan": true`, "both": `"require_plan": true, "require_reason": true`} {
		t.Run(name, func(t *testing.T) {
			people(t, teamPeople)
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			cfg := writeConfig(t, `{"targets": {"db-1": {}, "web-3": {`+rules+`}}}`)
			state, file := t.TempDir(), filepath.Join(t.TempDir(), "x.plan")
			ft := newFleetTool()
			ft.apply = failTargets("web-3")
			hand := []string{"--target", "web-3", "--reason", "CHG-1"}
			if strings.Contains(rules, "require_plan") {
				if _, _, err := fleetRun(t, ft, cfg, state, nil, append(hand, "--plan", file)...); err != nil {
					t.Fatal(err)
				}
				as(t, "bob")
				if _, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "plan", "approve", file); err != nil {
					t.Fatal(err)
				}
				as(t, "alice")
				_, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "apply", file)
				wantCode(t, err, ExitFailed, "")
			} else {
				_, _, err := fleetRun(t, ft, cfg, state, nil, hand...)
				wantCode(t, err, ExitFailed, "")
			}
			time.Sleep(5 * time.Millisecond)
			ft.apply = failTargets("db-1")
			out, _, _ := fleetRun(t, ft, cfg, state, nil, "--targets", "*", "--canary", "1", "--reason", "CHG-1")
			id := fleetID(t, out)
			ft.apply = nil
			_, _, err := resume(t, ft, cfg, state, id, "--targets", "*", "--reason", "CHG-1")
			m := regexp.MustCompile(`which isn't the fleet's, and starting would replace it: resume it with tool (.+), or leave the target out`).FindStringSubmatch(fmt.Sprint(err))
			if m == nil {
				t.Fatal(err)
			}
			words := strings.Fields(strings.Replace(m[1], "WHY", "CHG-2", 1))
			if i := slices.Index(words, "FILE"); i >= 0 {
				words[i] = file
			}
			before := ft.count("web-3")
			if _, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), words...); err != nil {
				t.Fatalf("%s: %v", m[1], err)
			}
			if ft.count("web-3") != before+1 {
				t.Errorf("web-3 ran %d times more", ft.count("web-3")-before)
			}
		})
	}
}

// What runs show prints for a stopped undo that --undo-on-failure started, on
// a target that takes a revert only with a plan, is taken as printed.
func TestRunsShowOfAStoppedUndoOnAPlanTarget(t *testing.T) {
	printed := regexp.MustCompile(`(?m)^continue it with: (?:tool (.+ --abandon --reason WHY), then undo the rest with )?` +
		`tool (.+ --plan FILE(?: --reason WHY)?), have someone else approve it with tool (.*)plan approve FILE, then run tool (.*)apply FILE$`)
	for _, rules := range []string{"", `, "require_reason": true, "confirm": true`} {
		for _, parked := range []bool{false, true} {
			t.Run(fmt.Sprintf("parked %t%s", parked, rules), func(t *testing.T) {
				as(t, "alice")
				setClock(t, utcTime("2026-03-02 09:00"), "UTC")
				p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_plan": true`+rules+`}}}`)
				p.tool.a.done = false
				undoA := &fakeStep{name: "un-a", applyErr: errors.New("undo boom")}
				var second engine.Step = &fakeStep{name: "un-b"}
				if parked {
					undoA.applyErr, second = nil, engine.WaitFor("soak", time.Hour)
				}
				tool := p.tool.systems()
				build := tool[0].Resources[0].Actions[0].Build
				tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
					steps, err := build(v)
					steps[0] = engine.Undo(steps[0], undoA)
					steps[1] = engine.Undo(steps[1], second)
					return steps, err
				}
				p.tool.b.done = false
				run := func(args ...string) (string, error) {
					t.Helper()
					out, _, err := execute(t.Context(), p.state, tool, strings.NewReader("yes\n"), append([]string{"--config", p.cfg}, args...)...)
					return out, err
				}
				must := func(args ...string) string {
					t.Helper()
					out, err := run(args...)
					if err != nil {
						t.Fatalf("%q: %v\n%s", args, err, out)
					}
					return out
				}
				approve := func(file string) {
					t.Helper()
					as(t, "bob")
					must("plan", "approve", file)
					as(t, "alice")
				}
				file := filepath.Join(t.TempDir(), "x.plan")
				must("--target", "prod", "s", "r", "ship", "--reason", "CHG-1", "--plan", file)
				approve(file)
				p.tool.c.applyErr = errors.New("boom")
				_, err := run("apply", file, "--undo-on-failure", "--yes")
				if parked {
					wantCode(t, err, ExitParked, "end the parked undo")
				} else {
					wantCode(t, err, ExitFailed, "boom")
				}
				p.tool.c.applyErr, undoA.applyErr = nil, nil

				id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(must("runs", "--output", "json"))[1]
				said := must("runs", "show", id)
				m := printed.FindStringSubmatch(said)
				if m == nil || (m[1] != "") != parked {
					t.Fatalf("command: %s", said)
				}
				words := func(line string) []string {
					return strings.Fields(strings.Replace(line, "WHY", "CHG-2", 1))
				}
				if parked {
					must(words(m[1])...)
				}
				undo := words(m[2])
				next := filepath.Join(t.TempDir(), "undo.plan")
				undo[slices.Index(undo, "FILE")] = next
				must(undo...)
				as(t, "bob")
				must(append(words(m[3]), "plan", "approve", next)...)
				as(t, "alice")
				_, err = run(append(words(m[4]), "apply", next, "--yes")...)
				if parked {
					wantCode(t, err, ExitParked, "")
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A failed run is shown with --resume where applying a plan isn't the way on:
// on a target that asks for none, and for a run that applied none.
func TestRunsShowNamesApplyOnlyForAPlannedRunThatNeedsAPlan(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(fmt.Sprintf("applied %t", applied), func(t *testing.T) {
			as(t, "alice")
			p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}}}}`)
			p.tool.a.done = false
			p.tool.c.applyErr = errors.New("boom")
			ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}
			if applied {
				p.mustRun(append(ship, "--plan", p.plan)...)
				as(t, "bob")
				p.mustRun("plan", "approve", p.plan)
				as(t, "alice")
				_, _, err := p.run("apply", p.plan)
				wantCode(t, err, ExitFailed, "boom")
			} else {
				_, _, err := p.run(ship...)
				wantCode(t, err, ExitFailed, "boom")
				// The rule came after the run, which applied no plan.
				p.cfg = writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_plan": true}}}`)
			}
			id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(p.mustRun("runs", "--output", "json"))[1]
			if said := p.mustRun("runs", "show", id); !regexp.MustCompile(`(?m)^continue it with: tool .+ s r ship --resume$`).MatchString(said) {
				t.Errorf("%s", said)
			}
		})
	}
}

// A run asked to resume over a revert is told the revert's command, with what
// the target asks of it.
func TestAResumeOverARevertNamesTheRevertsCommand(t *testing.T) {
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true}}}`)
	p.tool.a.done = false
	undo := &fakeStep{name: "un-a", applyErr: errors.New("undo boom")}
	tool := p.tool.systems()
	build := tool[0].Resources[0].Actions[0].Build
	tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
		steps, err := build(v)
		steps[0] = engine.Undo(steps[0], undo)
		steps[1] = engine.Undo(steps[1], &fakeStep{name: "un-b"})
		return steps, err
	}
	run := func(args ...string) error {
		t.Helper()
		_, _, err := execute(t.Context(), p.state, tool, strings.NewReader(""), append([]string{"--config", p.cfg, "--target", "prod", "s", "r", "ship"}, args...)...)
		return err
	}
	p.tool.c.applyErr = errors.New("boom")
	wantCode(t, run("--reason", "CHG-1"), ExitFailed, "boom")
	id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(p.mustRun("runs", "--output", "json"))[1]
	wantCode(t, run("--reason", "CHG-1", "--revert", id), ExitFailed, "undo boom")
	undo.applyErr = nil

	err := run("--reason", "CHG-1", "--resume")
	m := regexp.MustCompile(`is continued with (--revert \S+ --resume --reason WHY)`).FindStringSubmatch(fmt.Sprint(err))
	if m == nil {
		t.Fatal(err)
	}
	if err := run(strings.Fields(strings.Replace(m[1], "WHY", "CHG-2", 1))...); err != nil {
		t.Fatalf("%s: %v", m[1], err)
	}
}
