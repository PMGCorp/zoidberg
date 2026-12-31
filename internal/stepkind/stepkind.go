// Package stepkind holds what the engine and the command line both say of the
// steps an undo would leave.
package stepkind

import (
	"fmt"
	"strings"

	"github.com/PMGCorp/zoidberg/internal/printable"
)

// Leaves reports whether what the step s changes would stay after an undo: s
// declares none, and is neither a gate nor a wait. The engine sets it, since
// only it can tell a wait.
var Leaves func(s any) bool

// Aside leaves the gate, an *engine.Gate, out of the process's fingerprint: it
// asks about something beside the process, so a resume finds the same process
// with it or without it. The engine sets it.
var Aside func(gate any)

// Note names the steps an undo, as flag runs one, would leave as changed. names
// must hold at least one.
func Note(flag string, names []string) string {
	shown := make([]string, len(names))
	for i, n := range names {
		shown[i] = printable.Line(n)
	}
	what := "what they change"
	if len(names) == 1 {
		what = "what it changes"
	}
	return fmt.Sprintf("no undo is declared for %s: %s would leave %s", strings.Join(shown, ", "), flag, what)
}
