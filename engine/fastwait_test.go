package engine

import (
	"context"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/fastwait"
)

func TestAWaitOfAFastRunIsCountedAndOver(t *testing.T) {
	r := &Runner{skew: new(fastwait.Skew)}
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
	r := &Runner{skew: new(fastwait.Skew)}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if ch := r.after(ctx, time.Hour); ch != nil {
		t.Error("a run that was stopped has a wait that ends: the step would go on where it should stop")
	}
}

func TestRunsThatShareASkewGoOnFromWhereTheLastEnded(t *testing.T) {
	skew := new(fastwait.Skew)
	first := &Runner{skew: skew}
	<-first.after(context.Background(), time.Hour)
	second := &Runner{skew: skew}
	if got := second.clock().Sub(time.Now()); got < time.Hour-time.Minute {
		t.Errorf("the clock of a later run is %v ahead, want the hour the first one waited", got)
	}
}

func TestARunWhoseContextIsNotMarkedWaitsInRealTime(t *testing.T) {
	r := &Runner{}
	if fastwait.From(context.Background()) != nil {
		t.Fatal("a context is marked without being asked")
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
