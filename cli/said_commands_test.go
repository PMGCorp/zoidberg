package cli

import (
	"errors"
	"fmt"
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
	} {
		plans := strings.Contains(rules, "require_plan")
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
