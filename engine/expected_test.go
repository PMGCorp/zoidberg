package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/cred"
)

// sayStep's Check says what it expected and found before it answers.
type sayStep struct {
	name  string
	check func(ctx context.Context, env *Env, n int) (bool, error)
	apply func(ctx context.Context, env *Env) error
	n     int
}

func (s *sayStep) Name() string { return s.name }

func (s *sayStep) Check(ctx context.Context, env *Env) (bool, error) {
	s.n++
	return s.check(ctx, env, s.n)
}

func (s *sayStep) Apply(ctx context.Context, env *Env) error {
	if s.apply != nil {
		return s.apply(ctx, env)
	}
	return nil
}

// never is a step that is never done and says it found n of 3.
func never(name, found string) *sayStep {
	return &sayStep{name: name, check: func(_ context.Context, env *Env, _ int) (bool, error) {
		env.Expected("3 ready", found)
		return false, nil
	}}
}

type describedSay struct {
	*sayStep
	text string
	err  error
}

func (s describedSay) Describe(context.Context, *Env) (string, error) { return s.text, s.err }

const words = "expected 3 ready, found 2"

// sayRun runs r and returns the events, the printed text and the error.
func sayRun(t *testing.T, r *Runner, env *Env) ([]Event, string, error) {
	t.Helper()
	var events []Event
	var out bytes.Buffer
	env.Out, env.Observe = &out, collect(&events)
	err := r.Run(t.Context(), env)
	return events, out.String(), err
}

// A long value is cut before an escape that would cross the limit, not in it.
func TestTheCutOfAValueKeepsEscapesWhole(t *testing.T) {
	long := strings.Repeat("a", maxChangeLine-2)
	for _, c := range []struct{ value, want string }{
		{long + "\x1b[31m", long + " [...]"},
		{long + "\u202eb", long + " [...]"},
		{long + "bc", long + "bc"},
		{long + "bcd", long + "bc [...]"},
		{long + "bé", long + "b [...]"},
	} {
		if got := (&Env{}).shown(c.value); got != c.want {
			t.Errorf("%q: %q, want %q", c.value[len(long):], got[len(long):], c.want[len(long):])
		}
	}
}

// saidResults are the step results, as "step result words".
func saidResults(events []Event) []string {
	var out []string
	for _, e := range events {
		if e.Event == "step" && e.Result != "" {
			out = append(out, strings.TrimSpace(e.Step+" "+string(e.Result)+" "+expectation{e.Expected, e.Found}.String()))
		}
	}
	return out
}

func TestExpectedValuesAsTheyAreShown(t *testing.T) {
	scrub := &scrubber{}
	scrub.add([]string{"hunter2-long-secret", "ends-in-newline-secret\n"})
	env := &Env{scrub: scrub}
	for name, c := range map[string]struct{ expected, found, want string }{
		"both":                                {"3 ready", "2", "expected 3 ready, found 2"},
		"nothing found":                       {"3 ready", "", "expected 3 ready, found nothing"},
		"only spaces found":                   {"3 ready", " \n\t", "expected 3 ready, found nothing"},
		"no expected":                         {"", "2", "found 2"},
		"neither":                             {"  ", "", ""},
		"lines and control":                   {"a\nb", "x\x1b[2Jy\u202e", `expected a\nb, found x\x1b[2Jy\u202e`},
		"a credential":                        {"x", "pw=hunter2-long-secret.", "expected x, found pw=[redacted]."},
		"a credential in expected":            {"hunter2-long-secret", "x", "expected [redacted], found x"},
		"long":                                {"", strings.Repeat("a", 500), "found " + strings.Repeat("a", maxChangeLine) + " [...]"},
		"a credential over the cut":           {"", strings.Repeat("a", maxChangeLine-5) + "hunter2-long-secret", "found " + strings.Repeat("a", maxChangeLine-5) + "[reda [...]"},
		"a trailing newline":                  {"Running\n", "Pending\r\n", "expected Running, found Pending"},
		"spaces around":                       {" 3 ready ", "\t 2 of  3  ", "expected 3 ready, found 2 of  3"},
		"a credential that ends in a newline": {"x", "pw=ends-in-newline-secret\n", "expected x, found pw=[redacted]"},
	} {
		s := &sayStep{name: "s", check: func(_ context.Context, env *Env, _ int) (bool, error) {
			env.Expected(c.expected, c.found)
			return false, nil
		}}
		_, w, err := env.check(t.Context(), s)
		if got := w.String(); err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, c.want)
		}
		if strings.Contains(w.String(), "hunter2") {
			t.Errorf("%s: part of the credential is shown: %q", name, w)
		}
	}
	var none *Env
	none.Expected("a", "b") // does nothing
}

func TestWordsOnlyOfANotDoneCheck(t *testing.T) {
	env := &Env{}
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		done bool
		err  error
		want string
	}{
		"not done": {false, nil, words},
		"done":     {true, nil, ""},
		"error":    {false, boom, ""},
	} {
		env.Expected("left", "over")
		s := &sayStep{name: "s", check: func(_ context.Context, env *Env, _ int) (bool, error) {
			env.Expected("first", "call")
			env.Expected("3 ready", "2")
			return c.done, c.err
		}}
		if _, w, _ := env.check(t.Context(), s); w.String() != c.want {
			t.Errorf("%s: %q, want %q", name, w, c.want)
		}
	}
	// What was said before a check that says nothing is not its own.
	env.Expected("left", "over")
	if _, w, _ := env.check(t.Context(), &fakeStep{name: "quiet"}); w.String() != "" {
		t.Errorf("a quiet check: %q", w)
	}
}

func TestFailedVerifySaysWhatTheCheckFound(t *testing.T) {
	r := runner(t, never("roll", "2"))
	events, _, err := sayRun(t, r, &Env{})
	want := `step "roll": verify: applied, but its check still says not done: ` + words
	if err == nil || err.Error() != want || !errors.Is(err, errNotDoneAfterApply) {
		t.Fatalf("err = %v", err)
	}
	if got := saidResults(events); !slices.Equal(got, []string{"roll failed " + words}) {
		t.Errorf("events %q", got)
	}
	recs := readAudit(t, r.AuditPath)
	last := recs[len(recs)-1]
	if last.Expected != "3 ready" || last.Found != "2" || last.Error != "applied, but its check still says not done: "+words {
		t.Errorf("history %+v", last)
	}
}

func TestWithoutWordsNothingChanges(t *testing.T) {
	quiet := &sayStep{name: "roll", check: func(context.Context, *Env, int) (bool, error) { return false, nil }}
	r := runner(t, quiet)
	_, _, err := sayRun(t, r, &Env{})
	if err == nil || err.Error() != `step "roll": verify: applied, but its check still says not done` {
		t.Errorf("err = %v", err)
	}
	if got := (&NotDoneError{After: 10 * time.Minute, Checks: 60}).Error(); got != "not done after 10m (60 checks)" {
		t.Errorf("NotDoneError: %q", got)
	}
}

// Words said by a check that the run then got past never show beside what
// came after.
func TestNoOldWords(t *testing.T) {
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		step *sayStep
		want []string
	}{
		"done after not done": {
			&sayStep{name: "s", check: func(_ context.Context, env *Env, n int) (bool, error) {
				env.Expected("3 ready", "2")
				return n > 1, nil
			}},
			[]string{"s applied"},
		},
		"an apply error": {
			&sayStep{name: "s", check: func(_ context.Context, env *Env, _ int) (bool, error) {
				env.Expected("3 ready", "2")
				return false, nil
			}, apply: func(_ context.Context, env *Env) error {
				env.Expected("from", "apply")
				return boom
			}},
			[]string{"s failed"},
		},
		"a check error after words": {
			&sayStep{name: "s", check: func(_ context.Context, env *Env, n int) (bool, error) {
				env.Expected("3 ready", "2")
				if n > 1 {
					return false, boom
				}
				return false, nil
			}},
			[]string{"s failed"},
		},
	} {
		events, _, err := sayRun(t, runner(t, c.step), &Env{})
		if got := saidResults(events); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q (err %v)", name, got, c.want, err)
		}
		if err != nil && strings.Contains(err.Error(), "found") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestARetryAndTheNextStepStartEmpty(t *testing.T) {
	// The first attempt's apply fails; the next check says done.
	flaky := &sayStep{name: "flaky", check: func(_ context.Context, env *Env, n int) (bool, error) {
		env.Expected("3 ready", "2")
		return n > 1, nil
	}, apply: func(context.Context, *Env) error { return errors.New("try again") }}
	next := &sayStep{name: "next", check: func(_ context.Context, _ *Env, _ int) (bool, error) { return false, nil }}
	events, _, err := sayRun(t, runner(t, Limit(flaky, Limits{Attempts: 2}), next), &Env{})
	want := []string{"flaky retrying", "flaky applied", "next failed"}
	if got := saidResults(events); !slices.Equal(got, want) || strings.Contains(err.Error(), "found") {
		t.Errorf("%q, %v", got, err)
	}
}

// Words of an earlier attempt never stand beside the last one's result, and a
// step that stays not done keeps the last check's words.
func TestARetriedVerifySaysTheLastChecksWords(t *testing.T) {
	boom := errors.New("boom")
	const stayed = "applied, but its check still says not done: expected 3 ready, found 4"
	for name, c := range map[string]struct {
		last           error
		message, found string
	}{
		"never done":  {nil, stayed, "4"},
		"check error": {boom, "applied, but checking it again failed: boom", ""},
	} {
		// The checks are: before the apply, after it, and one for each
		// of the two later attempts.
		step := &sayStep{name: "s", check: func(_ context.Context, env *Env, n int) (bool, error) {
			env.Expected("3 ready", strconv.Itoa(n))
			if n == 4 {
				return false, c.last
			}
			return false, nil
		}}
		r := runner(t, Limit(step, Limits{Attempts: 3}))
		events, _, err := sayRun(t, r, &Env{})
		want := "expected 3 ready, found 4"
		if c.found == "" {
			want = ""
		}
		var failed Event
		for _, e := range events {
			if e.Result == Failed {
				failed = e
			}
		}
		if failed.Found != c.found || failed.Error != c.message || (expectation{failed.Expected, failed.Found}).String() != want {
			t.Errorf("%s: %+v, %v", name, failed, err)
		}
		recs := readAudit(t, r.AuditPath)
		if last := recs[len(recs)-1]; last.Found != c.found || last.Error != c.message {
			t.Errorf("%s: history %+v", name, last)
		}
	}
}

// A manual step's words are dropped, and don't reach the step after it.
func TestAManualStepsWordsAreNotShown(t *testing.T) {
	manual := &Manual{StepName: "call", Instruction: "call them", Done: func(_ context.Context, env *Env) (bool, error) {
		env.Expected("a call", "none")
		return false, nil
	}}
	quiet := &sayStep{name: "after", check: func(context.Context, *Env, int) (bool, error) { return false, nil }}
	events, out, err := sayRun(t, runner(t, manual, quiet), &Env{DryRun: true})
	if err != nil || strings.Contains(out, "found") || strings.Contains(strings.Join(saidResults(events), " "), "found") {
		t.Errorf("out %q, %v", out, err)
	}
	// Nor where an approved plan refuses the step.
	r := runner(t, manual)
	r.NoChange = []string{"call"}
	events, out, err = sayRun(t, r, &Env{})
	if !errors.Is(err, ErrNotApproved) || strings.Contains(err.Error()+out, "found") || strings.Contains(strings.Join(saidResults(events), " "), "found") {
		t.Errorf("refused: out %q, %v", out, err)
	}
}

func TestAWaitSaysTheFirstWordsOnceAndTheLastWhereItEnds(t *testing.T) {
	step := &sayStep{name: "rollout", check: func(_ context.Context, env *Env, n int) (bool, error) {
		env.Expected("3 ready", map[bool]string{true: "1", false: "2"}[n == 1])
		return false, nil
	}}
	r := runner(t, Limit(step, Limits{Poll: time.Millisecond, Within: 20 * time.Millisecond}))
	events, out, err := sayRun(t, r, &Env{})
	notDone, ok := errors.AsType[*NotDoneError](err)
	if !ok || notDone.Expected != "3 ready" || notDone.Found != "2" || !strings.HasSuffix(err.Error(), " checks): "+words) {
		t.Fatalf("err = %v", err)
	}
	if got, want := saidResults(events), []string{"rollout waiting expected 3 ready, found 1", "rollout failed " + words}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if !strings.Contains(out, "waiting     rollout (expected 3 ready, found 1; checking every 1ms for up to 20ms)") {
		t.Errorf("out %q", out)
	}
	// Once it is done, the wait says nothing of what it found before.
	step = &sayStep{name: "rollout", check: func(_ context.Context, env *Env, n int) (bool, error) {
		env.Expected("3 ready", "2")
		return n > 2, nil
	}}
	events, _, err = sayRun(t, runner(t, Limit(step, Limits{Poll: time.Millisecond, Within: time.Minute})), &Env{})
	if got, want := saidResults(events), []string{"rollout waiting " + words, "rollout waited"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("events %q, %v", got, err)
	}
}

func TestARunStoppedWhileItWaitsHasNoWordsWhereItStops(t *testing.T) {
	r := runner(t, Limit(never("rollout", "2"), Limits{Poll: time.Hour, Within: 2 * time.Hour}))
	ctx, cancel := context.WithCancelCause(t.Context())
	err := r.Run(ctx, &Env{Events: func(e Event) {
		if e.Result == Waiting {
			cancel(stopSignal{})
		}
	}})
	if !errors.Is(err, stopSignal{}) || !strings.HasSuffix(err.Error(), "stopped before check 2: interrupt") {
		t.Fatalf("err = %v", err)
	}
}

func TestATimeoutThatEndsACheckHasNoWords(t *testing.T) {
	step := &sayStep{name: "s", check: func(ctx context.Context, env *Env, _ int) (bool, error) {
		env.Expected("3 ready", "2")
		<-ctx.Done()
		return false, ctx.Err()
	}}
	events, _, err := sayRun(t, runner(t, Limit(step, Limits{Timeout: time.Millisecond})), &Env{})
	if got := saidResults(events); !slices.Equal(got, []string{"s failed"}) || strings.Contains(err.Error(), "found") {
		t.Errorf("%q, %v", got, err)
	}
}

func TestARefusedStepOfAnApprovedPlanSaysWhatMoved(t *testing.T) {
	r := runner(t, never("roll", "2"))
	r.NoChange = []string{"roll"}
	events, _, err := sayRun(t, r, &Env{})
	if !errors.Is(err, ErrNotApproved) || err.Error() != `step "roll": check: this step would change something the approved plan did not: `+words {
		t.Fatalf("err = %v", err)
	}
	if got := saidResults(events); !slices.Equal(got, []string{"roll failed " + words}) {
		t.Errorf("events %q", got)
	}
}

func TestAParkedRunSaysWhy(t *testing.T) {
	step := never("soak", "2")
	p := newParkRig(t, Limit(step, Limits{Poll: time.Hour, Within: 2 * time.Hour, Park: true}))
	var out bytes.Buffer
	var events []Event
	if err := p.run(false, &Env{Out: &out, Observe: collect(&events)}); !errors.Is(err, ErrParked) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "parked      soak ("+words+"; until Mon 2026-03-02 10:00 UTC)") {
		t.Errorf("out %q", out.String())
	}
	if got := saidResults(events); !slices.Equal(got, []string{"soak parked " + words}) {
		t.Errorf("events %q", got)
	}
	recs := readAudit(t, p.audit)
	if last := recs[len(recs)-1]; last.Expected != "3 ready" || last.Found != "2" {
		t.Errorf("history %+v", last)
	}
	// Past Within, the resume checks once more and fails with what it found.
	p.clock = p.clock.Add(3 * time.Hour)
	err := p.run(true, &Env{})
	if notDone, ok := errors.AsType[*NotDoneError](err); !ok || notDone.Found != "2" {
		t.Errorf("err = %v", err)
	}
}

func TestADryRunSaysWords(t *testing.T) {
	steps := []Step{
		never("plain", "2"),
		describedSay{never("described", "2"), "+ replicas", nil},
		describedSay{never("silent", "2"), "", nil},
		describedSay{never("blank", "2"), "  \n\t", nil},
		describedSay{never("broken", "2"), "", errors.New("no access")},
		Limit(never("waits", "2"), Limits{Poll: time.Second, Within: time.Minute}),
		Limit(never("parks", "2"), Limits{Poll: time.Hour, Within: 2 * time.Hour, Park: true}),
	}
	r := runner(t, steps...)
	r.now = func() time.Time { return time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC) }
	events, out, err := sayRun(t, r, &Env{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"would-apply plain\n    " + words + "\n",
		"would-apply described\n    + replicas\n",
		"would-apply silent\n    " + words + "\n",
		"would-apply blank\n    " + words + "\n",
		"would-apply broken\n    can't say what would change: no access\n",
		"would-wait  waits (" + words + "; would check every 1s for up to 1m)\n",
		"would-park  parks (" + words + "; would park until Mon 2026-03-02 10:00 UTC)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// The data has both.
	for _, e := range events {
		if e.Step == "described" && e.Result == WouldApply && (e.Changes != "+ replicas" || e.Found != "2") {
			t.Errorf("described: %+v", e)
		}
	}
}

// The lines a step result prints are the ones they were without words.
func TestStepTextWithoutWords(t *testing.T) {
	due := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		e    Event
		want string
	}{
		{Event{Result: Waiting, Wait: "1s", Within: "1m"}, "waiting     s (not done; checking every 1s for up to 1m)\n"},
		{Event{Result: WouldWait, Wait: "1s", Within: "1m"}, "would-wait  s (not done; would check every 1s for up to 1m)\n"},
		{Event{Result: Parked, Due: due}, "parked      s (until Mon 2026-03-02 10:00 UTC)\n"},
		{Event{Result: WouldPark, Due: due}, "would-park  s (would park until Mon 2026-03-02 10:00 UTC)\n"},
		{Event{Result: WouldApply}, "would-apply s\n"},
		{Event{Result: WouldApply, Changes: "+ a"}, "would-apply s\n    + a\n"},
	} {
		c.e.Step = "s"
		var out bytes.Buffer
		writeStepText(&out, c.e)
		if out.String() != c.want {
			t.Errorf("%s: %q, want %q", c.e.Result, out.String(), c.want)
		}
	}
}

func TestAGatesPlanSaysWordsAndKeepsThemToItsSteps(t *testing.T) {
	gate := &Gate{StepName: "go", Summary: "go on", Plan: true}
	steps := []Step{
		gate,
		never("plain", "2"),
		Limit(never("waits", "1"), Limits{Poll: time.Second, Within: time.Minute}),
		// What Describe says wins over the words.
		describedSay{never("described", "2"), "+ replicas", nil},
		&sayStep{name: "quiet", check: func(context.Context, *Env, int) (bool, error) { return false, nil }},
	}
	r := runner(t, steps...)
	var prompt bytes.Buffer
	env := &Env{Prompt: &prompt, In: strings.NewReader("no\n"), Out: io.Discard}
	err := r.Run(t.Context(), env)
	if !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), "found") {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{
		"would-apply plain\n        " + words + "\n",
		"would-wait  waits (expected 3 ready, found 1; would check every 1s for up to 1m)\n",
		"would-apply described\n        + replicas\n    would-apply quiet\nProceed?",
	} {
		if !strings.Contains(prompt.String(), want) {
			t.Errorf("plan lacks %q:\n%s", want, prompt.String())
		}
	}
	if env.said != (expectation{}) {
		t.Errorf("words left over: %v", env.said)
	}
}

// A found value that holds a credential made for the run is taken out
// wherever it is shown or kept.
func TestACredentialInTheFoundValueIsShownNowhere(t *testing.T) {
	v := &vault{}
	step := &sayStep{name: "connect"}
	step.check = func(ctx context.Context, env *Env, _ int) (bool, error) {
		c, err := cred.From(ctx).Get(ctx, "database/creds/app", v.make("database/creds/app"))
		if err != nil {
			return false, err
		}
		env.Expected("no login", "login with "+strings.Split(string(c.Data), `"`)[7])
		return false, nil
	}
	r := runner(t, step)
	r.RevokeCredential = v.revoke
	events, out, err := sayRun(t, r, &Env{})
	var said []string
	for _, rec := range readAuditAll(t, r.AuditPath) {
		said = append(said, rec.Error, rec.Expected, rec.Found)
	}
	for _, e := range events {
		said = append(said, e.Error, e.Expected, e.Found)
	}
	all := strings.Join(append(said, out, err.Error()), "\n")
	if strings.Contains(all, "s3cr3t-pw") || !strings.Contains(all, "login with [redacted]") || !errors.Is(err, errNotDoneAfterApply) {
		t.Errorf("shown:\n%s", all)
	}
}
