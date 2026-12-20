package engine

import (
	"context"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/fastwait"
)

func TestAWaitOfAFastRunIsCountedAndOver(t *testing.T) {
	r := &Runner{}
	r.fast = true
	before := r.clock()
	select {
	case <-r.after(context.Background(), time.Hour):
	default:
		t.Fatal("the wait of a fast run is not over at once")
	}
	if got := r.clock().Sub(before); got < time.Hour || got > time.Hour+time.Minute {
		t.Errorf("the clock ran %v ahead, want the hour waited", got)
	}
}

func TestAStoppedFastRunDoesNotGoOnThroughItsWait(t *testing.T) {
	r := &Runner{fast: true}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if ch := r.after(ctx, time.Hour); ch != nil {
		t.Error("a run that was stopped has a wait that ends: the step would go on where it should stop")
	}
}

func TestARunWhoseContextIsNotMarkedWaitsInRealTime(t *testing.T) {
	r := &Runner{}
	if r.fast || fastwait.On(context.Background()) {
		t.Fatal("a run is fast without being asked")
	}
	select {
	case <-r.after(context.Background(), 50*time.Millisecond):
		t.Fatal("a wait of 50ms was over at once")
	default:
	}
	if got := r.clock(); time.Since(got) > time.Second || time.Until(got) > time.Second {
		t.Errorf("the clock of a normal run is %v off the real time", time.Since(got))
	}
}
