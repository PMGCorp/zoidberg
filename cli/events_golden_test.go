package cli

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// The JSON events of one run, byte for byte, as `--output json` writes them
// (docs/reference/json-events.md): the start, step-start, step and end events
// of a run that has a skipped step, a gate and a failed step, with their field
// names. (ask, credential and fleet events are not in this run.) A reader of these lines (jq, a CI job, a bot)
// is promised that a field isn't removed, renamed or given a new meaning
// while "v" is 1 (docs/stability.md). New fields and events are allowed, so
// when one is added this file changes; when a line here loses or renames a
// field, the test fails, and that is a break: it needs a new "v" and a note in
// docs/upgrading.md.
func TestJSONEventsOfARunAreWhatV1Says(t *testing.T) {
	systems := []System{{Name: "db", Resources: []Resource{{Name: "users", Actions: []Action{{
		Name:   "create",
		Params: []Param{{Name: "env", Default: "prod"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{
				&fakeStep{name: "create-role"},
				&fakeStep{name: "already", done: true},
				&engine.Gate{StepName: "go", Summary: "Grants the role."},
				&fakeStep{name: "grant", applyErr: errors.New("boom")},
			}, nil
		},
	}}}}}}
	out, err := run(t, t.TempDir(), systems, "db", "users", "create", "--output", "json", "--yes")
	if err == nil {
		t.Fatalf("the failing step didn't fail the run:\n%s", out)
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "{") {
			lines = append(lines, l)
		}
	}
	got := regexp.MustCompile(`"run_id":"[0-9a-f-]{36}"`).ReplaceAllString(strings.Join(lines, "\n")+"\n", `"run_id":"RUN"`)
	want, err := os.ReadFile("testdata/events-v1.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the JSON events of a run changed.\ngot:\n%swant:\n%s\n"+
			"If a field was added, add it to testdata/events-v1.golden. If one was removed, renamed or re-meant, that is a break of the "+
			"promise in docs/stability.md: it needs a new \"v\" and an entry in docs/upgrading.md", got, want)
	}
}
