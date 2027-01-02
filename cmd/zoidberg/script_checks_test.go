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
		{"a comment above it", "true\n# The host.\n: \"${HOST:?}\"\n" + deploy, nil, []string{"true", "host", "echo-host"}, ""},
		{"a note on it", ": \"${HOST:?}\" # the host\n" + deploy, nil, []string{"the-host", "echo-host"}, ""},
		{"a second message", ": \"${HOST:?a host}\"\n: \"${HOST:?or a name}\"\n" + deploy, nil, []string{"check-host-2", "echo-host"}, "line 1 only checks"},
		{"two messages on a line", ": \"${HOST:?a host}\" \"${HOST:?or a name}\"\n" + deploy, nil, []string{"check-host-host", "echo-host"}, ""},
		{"the same message twice", ": \"${HOST:?a host}\"\n: \"${HOST:?a host}\"\n" + deploy, nil, []string{"echo-host"}, "line 2 only checks"},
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

// A check below a line that may change the value stays a step: the script
// stops there, and the action has to. Lines that can't leave it no step.
func TestACheckBelowALineThatMayChangeTheValueStays(t *testing.T) {
	const check, use = ": \"${DIR:?}\"\n", "echo \"$DIR\"\n"
	for _, above := range []string{
		". ./deploy.env", "source ./deploy.env", "unset DIR", `export A=1; eval "$SETUP"`,
		"export DIR=", `export "DIR="`, "DIR=", "readonly DIR=", "A=1 DIR=",
		"set -- \"$HOST\"", "set x", "X=$((DIR=0))", "A[DIR=0]=1", "export A=${B:DIR}",
		"declare -i A", "alias a=b",
		"cd() { DIR=; }\ncd /tmp", "f() { :; }; unset DIR", "set -e; . ./deploy.env", "unset -v A",
	} {
		t.Run(above, func(t *testing.T) {
			d := mustParse(t, above+"\n"+check+use)
			d.dropValueChecks()
			if len(d.Steps) != 2 || !strings.HasPrefix(d.Steps[0].Name, "check-") {
				t.Errorf("steps = %+v", d.Steps)
			}
		})
	}
	for _, above := range []string{
		"set -e", "set -euo pipefail", "set -o errexit +x", "cd /srv", `cd "$BASE" || exit 1`, "pushd /srv >/dev/null",
		"umask 077", "shopt -s nullglob", "ulimit -n 1024", "export A=1 B=\"x $DIR\"", "export DIR", "A=1 B=${C:-d}",
		"IFS=$'\\n\\t'", "unset A B", `: "${A:=d}"`, "f() { X=; }", "export PATH=\"$PATH:/x\" # tools",
	} {
		t.Run(above, func(t *testing.T) {
			d := mustParse(t, above+"\n"+check+use)
			d.dropValueChecks()
			if len(d.Steps) != 1 {
				t.Errorf("steps = %+v", d.Steps)
			}
		})
	}
	t.Run("a file sourced below", func(t *testing.T) {
		d := mustParse(t, check+". ./deploy.env\n"+use)
		d.dropValueChecks()
		if len(d.Steps) != 1 {
			t.Errorf("steps = %+v", d.Steps)
		}
	})
	// And the script's arguments, with the three scripts of the report.
	d := mustParse(t, "set -- \"$HOST\"\n: \"${1:?a host}\"\necho \"$1\"\n")
	d.dropValueChecks()
	if len(d.Steps) != 2 {
		t.Errorf("steps = %+v", d.Steps)
	}
}
