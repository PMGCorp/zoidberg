package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/lockleft"
)

// A lock lost while another is being taken is what the run says, and what was
// said of the other one, that it may be left, stays.
func TestLostErrKeepsThatALockMayBeLeft(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(engine.ErrLockLost)
	taking := fmt.Errorf("lock t: %w", lockleft.Add(fmt.Errorf("lock k: %w", context.Canceled), "; its lock may be left"))
	got := lostErr(ctx, taking)
	if want := engine.ErrLockLost.Error() + "; its lock may be left"; got.Error() != want || !errors.Is(got, engine.ErrLockLost) {
		t.Errorf("got %v, want %q", got, want)
	}
	if got := lostErr(ctx, context.Canceled); got != engine.ErrLockLost {
		t.Errorf("got %v", got)
	}
}
