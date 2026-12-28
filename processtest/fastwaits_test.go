package processtest_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/processtest"
)

// A wait that says done on its third check, and one that never does.
func pollsUntil(readyOn int, l engine.Limits) engine.Step {
	checks := 0
	return engine.WaitUntilDone("wait-ready", "the job", func(context.Context, *engine.Env) (bool, error) {
		checks++
		return checks >= readyOn, nil
	}, l)
}

// A step whose first two attempts fail and whose third works.
func retries(l engine.Limits) engine.Step {
	return engine.Limit(processtest.NewStep("upload").FailApply(2, errors.New("busy")), l)
}

// shape is what a run did, apart from when: its steps with their counts and
// limits, the exit code, and the audit lines without their times and run IDs.
func shape(res *processtest.Result, tool *processtest.Tool) []string {
	// A real run's checks take a little time of their own, so a wait that runs out
	// is checked a time or two fewer than the same wait run fast: the count is not compared.
	counts := regexp.MustCompile(`\(\d+ checks\)|checks=\d+`)
	var out []string
	for _, e := range res.Events {
		out = append(out, "event "+e.Event+" "+e.Step+" "+string(e.Result)+" attempt="+itoa(e.Attempt)+" checks="+itoa(e.Checks)+" wait="+e.Wait+" within="+e.Within+" err="+e.Error)
	}
	out = append(out, "code "+itoa(res.Code))
	for _, l := range tool.Audit() {
		out = append(out, "audit "+l.Run+" "+l.Step+" "+l.Result+" "+l.Error)
	}
	for i := range out {
		out[i] = counts.ReplaceAllString(out[i], "(N checks)")
	}
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestFastWaitsAreTheSameRunWithoutTheSleep(t *testing.T) {
	small := engine.Limits{Poll: 30 * time.Millisecond, Within: 400 * time.Millisecond}
	for name, c := range map[string]struct {
		step  func() engine.Step
		least time.Duration // the pauses the run really waits
	}{
		"polls until the third check": {func() engine.Step { return pollsUntil(3, small) }, 60 * time.Millisecond},
		"a wait that runs out":        {func() engine.Step { return pollsUntil(1<<30, small) }, 390 * time.Millisecond},
		"retries and succeeds on 3":   {func() engine.Step { return retries(engine.Limits{Attempts: 3, Wait: 25 * time.Millisecond}) }, 75 * time.Millisecond},
		"retries that run out":        {func() engine.Step { return retries(engine.Limits{Attempts: 2, Wait: 25 * time.Millisecond}) }, 25 * time.Millisecond},
	} {
		step, least := c.step, c.least
		t.Run(name, func(t *testing.T) {
			real := processtest.New(t, action(step()))
			start := time.Now()
			want := shape(real.Run(nil), real)
			took := time.Since(start)

			fast := processtest.New(t, action(step())).FastWaits()
			got := shape(fast.Run(nil), fast)

			if !slices.Equal(got, want) {
				t.Errorf("with FastWaits the run is\n%q\nwithout it\n%q", got, want)
			}
			// The negative control: without it the run waits its pauses.
			if took < least {
				t.Errorf("without FastWaits the run took %v, less than its pauses (%v): it did not wait", took, least)
			}
		})
	}
}

func TestFastWaitsFinishAnActionWhoseLimitsAreLong(t *testing.T) {
	long := engine.Limits{Poll: 5 * time.Second, Within: 10 * time.Minute}

	tool := processtest.New(t, action(pollsUntil(3, long))).FastWaits()
	start := time.Now()
	res := tool.Run(nil)
	took := time.Since(start)
	res.AssertSteps("wait-ready waiting", "wait-ready waited")
	if took > time.Second {
		t.Errorf("a wait of two polls of 5s took %v with FastWaits", took)
	}

	// The wait runs out: Within is judged by the clock the run advanced, so it ends after 12 polls, not never.
	tool = processtest.New(t, action(pollsUntil(1<<30, engine.Limits{Poll: 5 * time.Second, Within: time.Minute}))).FastWaits()
	start = time.Now()
	res = tool.Run(nil)
	took = time.Since(start)
	res.AssertFailed("wait-ready", "not done")
	if took > time.Second {
		t.Errorf("a wait that runs out after a minute took %v with FastWaits", took)
	}

	// A retry that succeeds on its third attempt, with pauses of 30s and a minute.
	tool = processtest.New(t, action(retries(engine.Limits{Attempts: 3, Wait: 30 * time.Second}))).FastWaits()
	start = time.Now()
	res = tool.Run(nil)
	took = time.Since(start)
	res.AssertSteps("upload retrying", "upload retrying", "upload applied")
	if took > time.Second {
		t.Errorf("two retries with pauses of 30s and 60s took %v with FastWaits", took)
	}
}

// Only FastWaits makes the difference: without it a run waits out its polls,
// and with it polls of a minute pass at once. The limits are far apart, so how
// loaded the machine is doesn't decide the test.
func TestFastWaitsAreWhatMakesTheRunShort(t *testing.T) {
	start := time.Now()
	processtest.New(t, action(pollsUntil(3, engine.Limits{Poll: 300 * time.Millisecond, Within: 10 * time.Second}))).Run(nil).AssertOK()
	if took := time.Since(start); took < 600*time.Millisecond {
		t.Errorf("without FastWaits the run took %v: it should wait two polls of 300ms", took)
	}
	start = time.Now()
	processtest.New(t, action(pollsUntil(3, engine.Limits{Poll: time.Minute, Within: time.Hour}))).FastWaits().Run(nil).AssertOK()
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("with FastWaits the run took %v: it should not wait for its polls of 1m", took)
	}
}

// auditOrder is the lines of the audit log in the order Audit gives them.
func auditOrder(tool *processtest.Tool) []string {
	var out []string
	for _, l := range tool.Audit() {
		out = append(out, l.Run+" "+l.Step+" "+l.Result)
	}
	return out
}

// A run that fails and a Resume that goes on: the audit reads in the order
// the lines were written, as it does without FastWaits, though the first run's
// waits took a long time that the second run's clock would not know of.
func TestFastWaitsKeepTheAuditInOrderAfterAResume(t *testing.T) {
	order := func(l engine.Limits, fast bool) ([]string, int, int) {
		var ready atomic.Bool
		wait := engine.WaitUntilDone("wait-ready", "the job", func(context.Context, *engine.Env) (bool, error) {
			return ready.Load(), nil
		}, l)
		tool := processtest.New(t, action(wait, processtest.NewStep("after")))
		if fast {
			tool.FastWaits()
		}
		first := tool.Run(nil)
		ready.Store(true)
		if fast {
			tool.FastWaits() // called again, as a helper that sets the tool up may: the clock goes on
		}
		second := tool.Resume(nil)
		return auditOrder(tool), first.Code, second.Code
	}
	want, code1, code2 := order(engine.Limits{Poll: 5 * time.Millisecond, Within: 20 * time.Millisecond}, false)
	got, fastCode1, fastCode2 := order(engine.Limits{Poll: 10 * time.Second, Within: 5 * time.Minute}, true)
	if !slices.Equal(got, want) {
		t.Errorf("with FastWaits the audit reads\n%q\nwithout it\n%q", got, want)
	}
	if fastCode1 != code1 || fastCode2 != code2 || code1 == 0 || code2 != 0 {
		t.Errorf("exit codes with FastWaits %d, %d; without %d, %d: want a failure and then a resume that works", fastCode1, fastCode2, code1, code2)
	}
}

// A step that parks the run after a fast wait is due, as in a real run, a poll
// after the run parked: the Resume that comes after the poll finds it done.
func TestFastWaitsLetAParkedRunResumeAfterItsPoll(t *testing.T) {
	var checks atomic.Int32
	park := engine.WaitUntilDone("park", "the job", func(context.Context, *engine.Env) (bool, error) {
		return checks.Add(1) > 1, nil
	}, engine.Limits{Park: true, Poll: 200 * time.Millisecond, Within: time.Minute})
	tool := processtest.New(t, action(pollsUntil(3, engine.Limits{Poll: 10 * time.Minute, Within: time.Hour}), park)).FastWaits()
	tool.Run(nil) // waits twice, 20 minutes of virtual time, and parks
	time.Sleep(300 * time.Millisecond)
	tool.Resume(nil).AssertOK()
}
