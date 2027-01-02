package main

import (
	"slices"
	"strings"
	"testing"
)

// A line that only checks for a value is no step when the parameter it makes is required anyway,
// and is a step named for what it does otherwise.
func TestImportingALineThatOnlyChecksForAValue(t *testing.T) {
	const deploy = "echo \"$HOST\"\n"
	for _, tc := range []struct {
		name, script string
		secrets      []string
		steps        []string
		said         string
	}{
		{"required", ": \"${HOST:?}\"\n" + deploy, nil, []string{"echo-host"}, "line 1 only checks for a value, so it is not a step: --host is required"},
		{"unquoted, two", ": ${HOST:?} ${1:?}\n" + deploy + "echo \"$1\"\n", nil, []string{"echo-host", "echo-1"}, "--host and --arg1 are required"},
		{"a secret isn't required", ": \"${API_TOKEN:?}\"\n" + deploy, nil, []string{"check-api-token", "echo-host"}, ""},
		{"made a secret", ": \"${HOST:?}\"\n" + deploy, []string{"HOST"}, []string{"check-host", "echo-host"}, ""},
		{"the shell's own", ": \"${HOME:?}\"\n" + deploy, nil, []string{"check-home", "echo-host"}, ""},
		{"a default elsewhere", "HOST=${HOST:-web1}\n: \"${HOST:?}\"\n" + deploy, nil, []string{"check-host", "echo-host"}, ""},
		{"the only step", ": \"${HOST:?}\"\n", nil, []string{"check-host"}, ""},
		{"a message the shell expands", ": \"${HOST:?set it for $USER}\"\n" + deploy, nil, []string{"check-host", "echo-host"}, ""},
		{"something after it", ": ${HOST:?}; echo x\n" + deploy, nil, []string{"echo-x", "echo-host"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := mustParse(t, tc.script)
			if err := d.applySecrets(tc.secrets); err != nil {
				t.Fatal(err)
			}
			d.dropValueChecks()
			var names []string
			for _, s := range d.Steps {
				names = append(names, s.Name)
			}
			if !slices.Equal(names, tc.steps) {
				t.Errorf("steps = %q, want %q", names, tc.steps)
			}
			var short, full strings.Builder
			printScriptSummary(&short, d, "new --notes")
			printScriptNotes(&full, d)
			for _, out := range []string{short.String(), full.String()} {
				out = strings.Join(strings.Fields(out), " ")
				if tc.said == "" && strings.Contains(out, "only checks") || !strings.Contains(out, tc.said) {
					t.Errorf("want %q in: %s", tc.said, out)
				}
			}
		})
	}
}

// What the script says about a missing value is kept, in the flag's help.
func TestTheMessageOfADroppedCheckIsTheFlagsHelp(t *testing.T) {
	d := mustParse(t, ": \"${HOST:?give the web host}\" \"${1:?the version}\"\necho \"$HOST $1\"\n")
	d.dropValueChecks()
	code := generateScript(t, d)
	for _, want := range []string{"the script's $HOST: give the web host", "the script's argument $1: the version"} {
		if !strings.Contains(code, want) {
			t.Errorf("no %q in:\n%s", want, code)
		}
	}
}
