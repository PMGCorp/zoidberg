// Package fastwait marks a context so that the engine does not sleep through a
// step's waits: processtest sets it, and nothing in a built tool does.
package fastwait

import "context"

type key struct{}

// With returns ctx marked: a run started with it counts the time a wait would
// take, and goes on at once.
func With(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, true) }

// On says ctx was marked by With.
func On(ctx context.Context) bool { v, _ := ctx.Value(key{}).(bool); return v }
