package cli

import (
	"strings"
	"testing"
)

// An action's --help shows its own flags first, under a heading of their own, and then the ones
// every action takes: nothing goes, and an action with no parameters is as it was.
func TestHelpShowsTheActionsOwnFlagsFirst(t *testing.T) {
	var seen Values
	sys := envTool(&seen)
	out, err := run(t, t.TempDir(), sys, "s", "r", "deploy", "--help")
	if err != nil {
		t.Fatal(err)
	}
	usage, rest, ok := strings.Cut(out, "\nFlags of this action:\n")
	own, rest, ok2 := strings.Cut(rest, "\nFlags of every action:\n")
	shared, global, ok3 := strings.Cut(rest, "\nGlobal Flags:\n")
	if !ok || !ok2 || !ok3 || !strings.Contains(usage, "Usage:\n  tool s r deploy [flags]\n") {
		t.Fatalf("--help:\n%s", out)
	}
	for section, want := range map[string]struct{ text, has, lacks string }{
		"own":    {own, "--env --lb", "--dry-run --help --reason --state-dir"},
		"shared": {shared, "--dry-run --help --reason", "--env --lb"},
		"global": {global, "--state-dir --target", "--env --dry-run"},
	} {
		for f := range strings.FieldsSeq(want.has) {
			if !strings.Contains(want.text, " "+f+" ") {
				t.Errorf("%s flags lack %s:\n%s", section, f, want.text)
			}
		}
		for f := range strings.FieldsSeq(want.lacks) {
			if strings.Contains(want.text, " "+f+" ") {
				t.Errorf("%s flags have %s:\n%s", section, f, want.text)
			}
		}
	}

	plain := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a"}}}}}}
	out, err = run(t, t.TempDir(), plain, "s", "r", "a", "--help")
	if err != nil || !strings.Contains(out, "\nFlags:\n") || strings.Contains(out, "Flags of") {
		t.Errorf("%v\n%s", err, out)
	}
}
