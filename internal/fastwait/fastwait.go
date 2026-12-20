// Package fastwait marks a context so that the engine does not sleep through a
// step's waits: processtest sets it, and nothing in a built tool does.
package fastwait

import (
	"context"
	"sync/atomic"
	"time"
)

// Skew is the time the waits of fast runs have counted so far. The clock of a
// run marked with it is the real clock plus the skew, so the runs that share
// one go on from where the last one ended, as real runs one after another do.
type Skew struct{ ns atomic.Int64 }

// Add counts a wait of d.
func (s *Skew) Add(d time.Duration) { s.ns.Add(int64(d)) }

// Get is the time counted so far; a nil Skew, that of a run that is not fast, has none.
func (s *Skew) Get() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.ns.Load())
}

type key struct{}

// With returns ctx marked: a run started with it counts the time a wait would
// take in s, and goes on at once.
func With(ctx context.Context, s *Skew) context.Context { return context.WithValue(ctx, key{}, s) }

// From is the Skew ctx was marked with by With, or nil.
func From(ctx context.Context) *Skew { s, _ := ctx.Value(key{}).(*Skew); return s }
