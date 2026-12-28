// Package readback marks a dry run that looks again at work a run has done, as a
// fleet does after its canary. The engine then says which steps a run would not
// read back after their apply, so that their answer isn't counted.
package readback

import "context"

type key struct{}

// With returns ctx marked: unread is told the name of each such step.
func With(ctx context.Context, unread func(step string)) context.Context {
	return context.WithValue(ctx, key{}, unread)
}

// From is what ctx was marked with by With, or nil.
func From(ctx context.Context) func(step string) {
	f, _ := ctx.Value(key{}).(func(string))
	return f
}
