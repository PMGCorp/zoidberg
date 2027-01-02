// Package stepkind holds what the engine and the command line both say of the
// steps an undo would leave.
package stepkind

import (
	"context"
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

type undoKey struct{}

// WithUndo returns ctx carrying how the command line says to undo a run, for a
// message of the engine's that names one: what a target asks of a command is
// the command line's to know.
func WithUndo(ctx context.Context, words func(id string) string) context.Context {
	return context.WithValue(ctx, undoKey{}, words)
}

// Undo is what to type to undo run id: as the command line says, or --revert id
// where nothing said.
func Undo(ctx context.Context, id string) string {
	if words, ok := ctx.Value(undoKey{}).(func(string) string); ok {
		return words(id)
	}
	return "--revert " + id
}

// Gone is why a revert doesn't undo a step that the action has no longer,
// under that name: it may have been renamed.
const Gone = "the action has no step of this name now"
