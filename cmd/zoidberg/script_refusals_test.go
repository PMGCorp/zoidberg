package main

import (
	"slices"
	"strings"
	"testing"
)

// Everything that is in the way of importing a script is said at once, a line each, in the order of
// the script, and nothing that only follows from another refusal.
func TestImportSaysEveryRefusalAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         []string // the start of each refusal, in order
	}{
		{"two lines", "cd \"$(dirname \"$0\")\"\nSTAMP=$(date +%s)\necho \"$STAMP\"\n",
			[]string{"line 1: this goes to the script's own folder", "line 2: a value made by a command"}},
		{"of every kind, sorted by line", "true && a() { echo; }\n{ X=1; Y=2; }\ntrap 'rm x' EXIT\necho \"$X $Y $@\"\nexit 0\necho $host $HOST\n",
			[]string{"line 1: a function defined inside", "line 2: X is set inside", "line 2: Y is set inside", "line 3: trap:", "line 4: $@ stands for", "line 5: exit ends", "the variables host and HOST map to"}},
		{"after a definition", "f() { echo; }; export A=$(date); f\nread x\n",
			[]string{"line 1: a value made by a command", "line 2: read waits"}},
		{"what a refused line sets is still set", "HOST=$(cat h)\necho \"$HOST $host\"\n",
			[]string{"line 1: a value made by a command"}},
		{"nothing but refused lines", "exec ./run\n", []string{"line 1: exec replaces"}},
		{"an exit before a refused line", "echo a\nexit 0\nread x\n", []string{"line 2: exit ends", "line 3: read waits"}},
		{"the same name set twice", "{ X=1; X=2; }\necho $X\necho $X\n", []string{"line 1: X is set inside"}},
		{"reading stops at an open quote", "read x\necho 'a\ntrap x EXIT\n",
			[]string{"line 1: read waits", "line 2: an open quote or bracket"}},
		{"and at a stray fi", "read x\nfi\ntrap x EXIT\n", []string{"line 1: read waits", "line 2: a closing fi"}},
		{"and at an open here-document", "read x\ncat <<END\ntrap x EXIT\n", []string{"line 1: read waits", "line 2: the here-document"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseScript("deploy.sh", []byte(tc.script))
			if err == nil {
				t.Fatal("imported")
			}
			got := strings.Split(err.Error(), "\n")
			if !slices.EqualFunc(got, tc.want, strings.HasPrefix) {
				t.Errorf("refusals:\n%s\nwant %q", err, tc.want)
			}
		})
	}
}
