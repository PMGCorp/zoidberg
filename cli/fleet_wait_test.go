package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// waitTool is the action s r ship of one step whose check reads what its apply
// did, so that a test can take a target's work away, or make the check fail.
type waitTool struct {
	mu   sync.Mutex
	done map[string]bool
	// says, if set, answers a check of a target whose step is applied.
	says  func(ctx context.Context, env *engine.Env) (bool, error)
	extra []engine.Step
	// params are the action's; applyErr, if set, is asked before an apply.
	params   []Param
	applyErr func(target string) error
}

func (*waitTool) Name() string { return "verify" }
func (w *waitTool) Check(ctx context.Context, env *engine.Env) (bool, error) {
	w.mu.Lock()
	done, says := w.done[env.Target()], w.says
	w.mu.Unlock()
	if done && says != nil {
		return says(ctx, env)
	}
	return done, nil
}
func (w *waitTool) Apply(_ context.Context, env *engine.Env) error {
	if w.applyErr != nil {
		if err := w.applyErr(env.Target()); err != nil {
			return err
		}
	}
	w.set(env.Target(), true)
	return nil
}
func (w *waitTool) set(target string, done bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.done[target] = done
}
func (w *waitTool) applied(target string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.done[target]
}

func newWaitTool() *waitTool { return &waitTool{done: map[string]bool{}} }

func (w *waitTool) systems() []System {
	ship := Action{Name: "ship", Steps: append([]engine.Step{w}, w.extra...)}
	if w.params != nil {
		steps := ship.Steps
		ship.Steps, ship.Params = nil, w.params
		ship.Build = func(Values) ([]engine.Step, error) { return steps, nil }
	}
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{ship}}}}}
}

func (w *waitTool) run(t *testing.T, ctx context.Context, cfg, state string, args ...string) (string, string, error) {
	t.Helper()
	as(t, "alice")
	return execute(ctx, state, w.systems(), strings.NewReader(""), append([]string{"--config", cfg, "s", "r", "ship", "--targets", "*"}, args...)...)
}

// pauses replaces the fleet's pause with one that only moves the clock on, and
// calls at with the number of the pause, from 1.
type pauses struct {
	took []time.Duration
	ctx  context.Context // the last pause's
}

func fakePauses(t *testing.T, at func(n int)) *pauses {
	clock := newRecClock(t)
	p := &pauses{}
	old := fleetPause
	fleetPause = func(ctx context.Context, d time.Duration) {
		p.ctx = ctx
		p.took = append(p.took, d)
		clock.at = clock.at.Add(d)
		if at != nil {
			at(len(p.took))
		}
	}
	t.Cleanup(func() { fleetPause = old })
	return p
}

func (p *pauses) total() (sum time.Duration) {
	for _, d := range p.took {
		sum += d
	}
	return sum
}

const threeTargets = `{"targets": {"a": {}, "b": {}, "c": {}}}`

var canaryFlags = []string{"--canary", "1", "--canary-wait", "10m"}

func TestCanaryWaitThenTheRestRun(t *testing.T) {
	w := newWaitTool()
	p := fakePauses(t, func(int) {
		if !w.applied("a") || w.applied("b") || w.applied("c") {
			t.Errorf("during the wait, applied: %v", w.done)
		}
	})
	cfg := writeConfig(t, threeTargets)
	out, errOut, err := w.run(t, t.Context(), cfg, t.TempDir(), canaryFlags...)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if p.total() != 10*time.Minute || slices.Max(p.took) > fleetWake {
		t.Errorf("paused %v", p.took)
	}
	for _, want := range []string{
		"canary a succeeded: waiting 10m, until Thu 2026-12-10 09:10:00 UTC, before the other 2 targets\n",
		"canary a is still done: starting the other 2 targets\n",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("no %q in:\n%s", want, errOut)
		}
	}
	if !w.applied("b") || !w.applied("c") || !strings.Contains(out, "3 of 3 targets succeeded") {
		t.Errorf("applied %v\n%s", w.done, out)
	}
}

func TestCanaryWaitStopsTheFleetWhenTheCanaryIsNoLongerDone(t *testing.T) {
	for name, output := range map[string]string{"text": "text", "json": "json"} {
		t.Run(name, func(t *testing.T) {
			w := newWaitTool()
			broken := false
			w.says = func(_ context.Context, env *engine.Env) (bool, error) {
				if broken && env.Target() == "a" {
					env.Expected("3 replicas ready", "2")
					return false, nil
				}
				return true, nil
			}
			p := fakePauses(t, func(int) { broken = true })
			cfg := writeConfig(t, threeTargets)
			out, errOut, err := w.run(t, t.Context(), cfg, t.TempDir(), append(canaryFlags, "--output", output)...)
			if ExitCode(err) != ExitFailed || err.Error() != "canary a is no longer done after the wait: 2 targets not started" {
				t.Fatalf("exit %d: %v\n%s\n%s", ExitCode(err), err, out, errOut)
			}
			if w.applied("b") || w.applied("c") || p.total() != 10*time.Minute {
				t.Errorf("applied %v, paused %v", w.done, p.total())
			}
			if output == "text" {
				rows := summaryRows(t, out)
				if rows["a"] != [2]string{"ok", "no longer done: verify: expected 3 replicas ready, found 2"} || rows["b"][0] != "not-started" {
					t.Errorf("rows %q", rows)
				}
				if !strings.Contains(out, "the rest weren't started: canary a is no longer done after the wait\n") {
					t.Errorf("out:\n%s", out)
				}
				return
			}
			var waited, fleet map[string]any
			for line := range strings.Lines(out) {
				var e map[string]any
				if err := json.Unmarshal([]byte(line), &e); err != nil {
					t.Fatalf("%q: %v", line, err)
				}
				switch e["event"] {
				case "fleet-wait":
					waited = e
				case "fleet":
					fleet = e
				}
			}
			if waited["seconds"] != 600.0 || waited["until"] != "2026-12-10T09:10:00Z" || waited["waiting"] != 2.0 || waited["fleet_id"] != fleet["fleet_id"] {
				t.Errorf("fleet-wait %v", waited)
			}
			if fleet["stopped"] != "canary a is no longer done after the wait" || fleet["ok"] != 1.0 || fleet["not_started"] != 2.0 {
				t.Errorf("fleet %v", fleet)
			}
		})
	}
}

// A step that would wait, having been done, is no longer done.
func TestCanaryWaitReadsAStepThatWaits(t *testing.T) {
	w := newWaitTool()
	job := &fakeStep{name: "job", done: false}
	w.extra = []engine.Step{engine.Limit(&healthStep{job}, engine.Limits{Poll: time.Second, Within: time.Minute})}
	fakePauses(t, func(int) { job.done = false })
	job.done = true
	out, _, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), canaryFlags...)
	if ExitCode(err) != ExitFailed || !strings.Contains(out, "no longer done: job") {
		t.Errorf("exit %d: %v\n%s", ExitCode(err), err, out)
	}
}

// A person's step with a Done is read like any other: not done stops the fleet.
func TestCanaryWaitReadsAPersonsStepWithDone(t *testing.T) {
	for _, tt := range []struct {
		name  string
		after bool // what Done says once the wait is over
		code  int
		note  string
	}{
		{"no longer done", false, ExitFailed, "no longer done: signed"},
		{"still done", true, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWaitTool()
			signed := true
			w.extra = []engine.Step{&engine.Manual{StepName: "signed", Instruction: "Sign it.",
				Done: func(context.Context, *engine.Env) (bool, error) { return signed, nil }}}
			fakePauses(t, func(int) { signed = tt.after })
			out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), canaryFlags...)
			if ExitCode(err) != tt.code || w.applied("b") != tt.after {
				t.Fatalf("exit %d: %v, b applied %v\n%s\n%s", ExitCode(err), err, w.applied("b"), out, errOut)
			}
			if got := summaryRows(t, out)["a"]; got != [2]string{"ok", tt.note} {
				t.Errorf("row of a: %q\n%s", got, out)
			}
		})
	}
}

// A run asks a gate, and a person's step without Done, every time, so the look
// has nothing to read in them, and a gate's measured text isn't read for it.
func TestCanaryWaitLeavesOutWhatARunAlwaysAsks(t *testing.T) {
	w := newWaitTool()
	measured := 0
	w.extra = []engine.Step{
		&engine.Manual{StepName: "call", Instruction: "Call them."},
		&engine.Gate{StepName: "sure", Summary: "sure?", Measured: engine.TextFrom(
			func(context.Context, *engine.Env) (string, error) { measured++; return "lag 3 s", nil })},
	}
	var atWait int
	fakePauses(t, func(int) { atWait = measured })
	as(t, "alice")
	// One byte a read, so that one run's reader leaves the next run its answers.
	in := iotest.OneByteReader(strings.NewReader(strings.Repeat("yes\n", 6)))
	out, errOut, err := execute(t.Context(), t.TempDir(), w.systems(), in,
		append([]string{"--config", writeConfig(t, threeTargets), "s", "r", "ship", "--targets", "*"}, canaryFlags...)...)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	// The two other targets' gates read it once each, after the look.
	if !w.applied("c") || measured != 3*atWait {
		t.Errorf("c applied %v; measured %d times, %d before the wait", w.applied("c"), measured, atWait)
	}
}

// healthStep is done when its fakeStep says so, and applies nothing.
type healthStep struct{ *fakeStep }

func (h *healthStep) Check(context.Context, *engine.Env) (bool, error) { return h.done, nil }

func TestCanaryWaitLeavesOutWhatARunDoesNotReadBack(t *testing.T) {
	w := newWaitTool()
	var isApply, unverified int
	w.extra = []engine.Step{
		&lintStep{name: "no-check", rule: engine.RuleNoCheck},
		&lintStep{name: "check-is-apply", rule: engine.RuleCheckIsApply, checks: &isApply},
		engine.Limit(&lintStep{name: "no-verify", checks: &unverified}, engine.Limits{NoVerify: true}),
		&engine.Gate{StepName: "sure", Summary: "sure?"},
	}
	var before [2]int
	fakePauses(t, func(int) { before = [2]int{isApply, unverified} })
	out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), append(canaryFlags, "--yes")...)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	// Both other targets run after the look: take their checks out.
	if got := [2]int{isApply - 3*before[0], unverified - 3*before[1]}; got != [2]int{0, 1} {
		t.Errorf("the look called check-is-apply %d times and no-verify %d, want 0 and 1", got[0], got[1])
	}
}

// lintStep's check never says done, and it lints as rule says.
type lintStep struct {
	name, rule string
	checks     *int
}

func (l *lintStep) Name() string { return l.name }
func (l *lintStep) Check(context.Context, *engine.Env) (bool, error) {
	if l.checks != nil {
		*l.checks++
	}
	return l.rule == "" && l.checks != nil && *l.checks == 0, nil
}
func (l *lintStep) Apply(context.Context, *engine.Env) error { return nil }
func (l *lintStep) Lint() []engine.Finding {
	if l.rule == "" {
		return nil
	}
	return []engine.Finding{{Rule: l.rule}}
}

func TestCanaryWaitLooksAgainWhenACheckFails(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fails int // how many looks fail
		code  int
		apart int // pauses between looks
	}{{"once", 1, ExitOK, 1}, {"twice", 2, ExitOK, 2}, {"every time", 99, ExitFailed, 2}} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWaitTool()
			fails, looking := tt.fails, false
			w.says = func(_ context.Context, env *engine.Env) (bool, error) {
				if looking && env.Target() == "a" && fails > 0 {
					fails--
					return false, errors.New("connection reset")
				}
				return true, nil
			}
			p := fakePauses(t, func(int) { looking = true })
			out, _, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), canaryFlags...)
			if ExitCode(err) != tt.code {
				t.Fatalf("exit %d: %v\n%s", ExitCode(err), err, out)
			}
			apart := 0
			for _, d := range p.took {
				if d == fleetLooksApart {
					apart++
				}
			}
			if apart != tt.apart {
				t.Errorf("%d pauses between looks, want %d", apart, tt.apart)
			}
			if tt.code != ExitOK {
				if !strings.Contains(out, "couldn't be checked after the wait: ") || !strings.Contains(out, "connection reset") || w.applied("b") {
					t.Errorf("out:\n%s", out)
				}
			}
		})
	}
}

// The canary's lock is free during the wait, and someone who holds it at the end
// stops the fleet, with the lock named.
func TestCanaryWaitAndTheCanarysLock(t *testing.T) {
	w := newWaitTool()
	state := t.TempDir()
	var held store.Lease
	p := fakePauses(t, func(n int) {
		if n != 1 {
			return
		}
		var err error
		if held, err = store.Local(state).Dir(actionKey([]string{"s", "r", "ship"}, &target{name: "a"}, nil)).Lock(t.Context()); err != nil {
			t.Errorf("the canary's lock during the wait: %v", err)
		}
	})
	out, _, err := w.run(t, t.Context(), writeConfig(t, threeTargets), state, canaryFlags...)
	if held != nil {
		held.Close()
	}
	const why = "canary a couldn't be checked after the wait: a run of s r ship on target a holds its lock"
	if ExitCode(err) != ExitFailed || !strings.Contains(out, "the rest weren't started: "+why+"\n") || w.applied("b") {
		t.Errorf("exit %d: %v\n%s", ExitCode(err), err, out)
	}
	if got := p.total(); got != 10*time.Minute+2*fleetLooksApart {
		t.Errorf("paused %v", got)
	}
}

// The look writes nothing and sends nothing: the canary's state, history and
// webhook are as its run left them.
func TestCanaryWaitLookLeavesNoTrace(t *testing.T) {
	var mu sync.Mutex
	posts := 0
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		posts++
		mu.Unlock()
	}))
	defer hook.Close()
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	cfg := writeConfig(t, `{"targets": {"a": {"webhook": "env:TEST_RUN_WEBHOOK"}, "b": {}}}`)
	state := t.TempDir()
	files := func() map[string]string {
		got := map[string]string{}
		err := filepath.WalkDir(state, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.Contains(path, "target-a") || strings.HasSuffix(path, "lock") {
				return err
			}
			b, err := os.ReadFile(path)
			got[path] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	w := newWaitTool()
	var before map[string]string
	var sent int
	fakePauses(t, func(n int) {
		if n == 1 {
			before = files()
			mu.Lock()
			sent = posts
			mu.Unlock()
		}
	})
	if out, errOut, err := w.run(t, t.Context(), cfg, state, canaryFlags...); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if after := files(); len(before) < 2 || !maps.Equal(before, after) {
		t.Errorf("the canary's files changed from %v to %v", before, after)
	}
	mu.Lock()
	defer mu.Unlock()
	if sent == 0 || posts != sent {
		t.Errorf("%d webhook posts by the end of the canary, %d at the end", sent, posts)
	}
}

// What a check found goes into the note, the summary and the events with the
// run's credential taken out.
func TestCanaryWaitKeepsSecretsOut(t *testing.T) {
	for _, tt := range []struct {
		output, note string
		fails        bool
	}{
		{output: "text", note: "no longer done: verify"},
		{output: "json", note: "no longer done: verify"},
		{output: "text", note: "couldn't be checked after the wait: ", fails: true},
		{output: "json", note: "couldn't be checked after the wait: ", fails: true},
	} {
		svc := &credService{}
		svc.install(t)
		w := newWaitTool()
		looking := false
		w.says = func(ctx context.Context, env *engine.Env) (bool, error) {
			if err := (credUse{svc: svc}).use(ctx); err != nil {
				return false, err
			}
			switch {
			case !looking:
				return true, nil
			case tt.fails:
				return false, errors.New("login failed for v-app-1:s3cr3t-pw")
			}
			env.Expected("a connection", "refused for v-app-1:s3cr3t-pw")
			return false, nil
		}
		fakePauses(t, func(int) { looking = true })
		out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), append(canaryFlags, "--output", tt.output)...)
		if ExitCode(err) != ExitFailed || !strings.Contains(out, tt.note) {
			t.Fatalf("%s: exit %d: %v\n%s", tt.output, ExitCode(err), err, out)
		}
		if strings.Contains(out+errOut+err.Error(), "s3cr3t-pw") {
			t.Errorf("%s: the secret is shown:\n%s\n%s", tt.output, out, errOut)
		}
	}
}

func TestCanaryWaitFlag(t *testing.T) {
	cfg := writeConfig(t, threeTargets)
	for _, args := range [][]string{
		{"--targets", "*", "--canary-wait", "10m"},
		{"--targets", "*", "--canary", "1", "--canary-wait", "0"},
		{"--targets", "*", "--canary", "1", "--canary-wait=-5m"},
		{"--targets", "*", "--canary", "1", "--canary-wait", "soon"},
		{"--target", "a", "--canary-wait", "10m"},
	} {
		w := newWaitTool()
		as(t, "alice")
		_, _, err := execute(t.Context(), t.TempDir(), w.systems(), strings.NewReader(""), append([]string{"--config", cfg, "s", "r", "ship"}, args...)...)
		if ExitCode(err) != ExitUsage || len(w.done) != 0 {
			t.Errorf("%v: exit %d (%v)", args, ExitCode(err), err)
		}
	}
}

func TestCanaryWaitDoesNotWaitWithoutNeed(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		code int
	}{
		{"the canary is every target", []string{"--canary", "3"}, ExitOK},
		{"a failed canary", []string{"--canary", "1"}, ExitFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWaitTool()
			if tt.code != ExitOK {
				w.says = func(context.Context, *engine.Env) (bool, error) { return false, nil }
			}
			p := fakePauses(t, nil)
			out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), append(tt.args, "--canary-wait", "10m")...)
			if ExitCode(err) != tt.code || len(p.took) != 0 || strings.Contains(errOut, "waiting") {
				t.Errorf("exit %d (%v), paused %v\n%s\n%s", ExitCode(err), err, p.took, out, errOut)
			}
		})
	}
}

func TestCanaryWaitDryRun(t *testing.T) {
	w := newWaitTool()
	p := fakePauses(t, nil)
	out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), append(canaryFlags, "--dry-run", "--output", "json")...)
	if err != nil || len(p.took) != 0 {
		t.Fatalf("%v, paused %v", err, p.took)
	}
	if want := "a run would wait 10m here and read the checks of canary a again, before the other 2 targets\n"; !strings.Contains(errOut, want) {
		t.Errorf("no %q in:\n%s", want, errOut)
	}
	i := strings.Index(out, `"event":"fleet-wait"`)
	if i < 0 {
		t.Fatalf("no fleet-wait in:\n%s", out)
	}
	if line, _, _ := strings.Cut(out[i:], "\n"); strings.Contains(line, "until") {
		t.Errorf("a dry run's fleet-wait has until: %s", line)
	}
}

// A window that closes during the wait refuses the rest, as it does a run.
func TestCanaryWaitPastTheWindow(t *testing.T) {
	w := newWaitTool()
	fakePauses(t, nil)
	cfg := writeConfig(t, `{"targets": {
  "a": {"windows": [{"days": "mon-sun", "from": "08:00", "to": "09:05", "zone": "UTC"}]},
  "b": {"windows": [{"days": "mon-sun", "from": "08:00", "to": "09:05", "zone": "UTC"}]}}}`)
	out, _, err := w.run(t, t.Context(), cfg, t.TempDir(), canaryFlags...)
	rows := summaryRows(t, out)
	if ExitCode(err) != ExitOutsideWindow || rows["a"][0] != "ok" || rows["b"][0] != "outside-window" || w.applied("b") {
		t.Errorf("exit %d (%v)\n%s", ExitCode(err), err, out)
	}
}

// --resume --fleet waits what is left since the canary ended, and never more
// than the whole wait.
func TestCanaryWaitResumed(t *testing.T) {
	for _, tt := range []struct {
		name  string
		later time.Duration // from the canary's end to the resume
		flag  bool
		want  time.Duration
		says  string
	}{
		{"4m later", 4 * time.Minute, true, 6 * time.Minute, "canary a succeeded: waiting 6m, until"},
		{"20m later", 20 * time.Minute, true, 0, "canary a succeeded more than 10m ago: reading the checks again"},
		{"by a clock behind", -time.Hour, true, 10 * time.Minute, "waiting 10m"},
		{"without the flag", time.Minute, false, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWaitTool()
			broken := true
			w.says = func(_ context.Context, env *engine.Env) (bool, error) { return !broken || env.Target() != "a", nil }
			fakePauses(t, func(int) {})
			// The first fleet waits, and stops at the look, so only a has run.
			broken = false
			fakePauses(t, func(int) { broken = true })
			cfg, state := writeConfig(t, threeTargets), t.TempDir()
			start := now()
			out, _, err := w.run(t, t.Context(), cfg, state, canaryFlags...)
			if ExitCode(err) != ExitFailed {
				t.Fatalf("the first fleet: %v\n%s", err, out)
			}
			_, id, _ := strings.Cut(out, "\nfleet ")
			broken = false
			p := fakePauses(t, nil)
			at := start.Add(tt.later)
			now = func() time.Time { return at.Add(p.total()) }
			args := []string{"--resume", "--fleet", strings.TrimSpace(id), "--canary", "1"}
			if tt.flag {
				args = append(args, "--canary-wait", "10m")
			}
			out, errOut, err := w.run(t, t.Context(), cfg, state, args...)
			if err != nil {
				t.Fatalf("%v\n%s\n%s", err, out, errOut)
			}
			if p.total() != tt.want || !strings.Contains(errOut, tt.says) || !w.applied("b") || !w.applied("c") {
				t.Errorf("paused %v, want %v\n%s", p.total(), tt.want, errOut)
			}
		})
	}
}

// moreStep is a second step, whose check is the test's, and that applies nothing.
type moreStep struct {
	check func(env *engine.Env) (bool, error)
}

func (*moreStep) Name() string                                             { return "more" }
func (m *moreStep) Check(_ context.Context, env *engine.Env) (bool, error) { return m.check(env) }
func (*moreStep) Apply(context.Context, *engine.Env) error                 { return nil }

// Every result a dry run has: the look goes on only for those it knows to be
// fine.
func TestCanaryWaitByEveryResultOfTheLook(t *testing.T) {
	limited := func(l engine.Limits) func(*moreStep) engine.Step {
		return func(m *moreStep) engine.Step { return engine.Limit(m, l) }
	}
	plain := func(m *moreStep) engine.Step { return m }
	manual := func(m *moreStep) engine.Step {
		return &engine.Manual{StepName: "more", Instruction: "Sign it.",
			Done: func(_ context.Context, env *engine.Env) (bool, error) { return m.check(env) }}
	}
	const notDone, unread = "no longer done: more", "couldn't be checked after the wait: "
	for _, tt := range []struct {
		result string // of the step more, at the look
		step   func(*moreStep) engine.Step
		done   bool
		err    error
		note   string // of the canary; empty when the rest start
	}{
		{result: "would-skip", step: plain, done: true},
		{result: "would-apply", step: plain, note: notDone},
		{result: "would-wait", step: limited(engine.Limits{Poll: time.Second, Within: time.Minute}), note: notDone},
		{result: "would-park", step: limited(engine.Limits{Poll: time.Second, Within: time.Minute, Park: true}), note: notDone},
		{result: "would-ask", step: manual, note: notDone},
		{result: "unknown", step: plain, err: engine.ErrNoOutput},
		{result: "failed", step: plain, err: errors.New("connection reset"), note: unread},
	} {
		t.Run(tt.result, func(t *testing.T) {
			w := newWaitTool()
			looking := false
			w.extra = []engine.Step{tt.step(&moreStep{func(env *engine.Env) (bool, error) {
				if looking && env.Target() == "a" {
					return tt.done, tt.err
				}
				return true, nil
			}})}
			fakePauses(t, func(int) { looking = true })
			out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), canaryFlags...)
			code := ExitOK
			if tt.note != "" {
				code = ExitFailed
			}
			if ExitCode(err) != code || w.applied("b") != (tt.note == "") {
				t.Fatalf("exit %d: %v, b applied %v\n%s\n%s", ExitCode(err), err, w.applied("b"), out, errOut)
			}
			if got := summaryRows(t, out)["a"][1]; !strings.HasPrefix(got, tt.note) || (got == "") != (tt.note == "") {
				t.Errorf("note of a: %q, want %q", got, tt.note)
			}
		})
	}
}

// A timed wait is not read: the look, which has none of the run's state, would
// start it again and park.
func TestCanaryWaitLeavesOutATimedWait(t *testing.T) {
	w := newWaitTool()
	w.extra = []engine.Step{engine.WaitFor("settle", time.Hour)}
	clock := newRecClock(t)
	cfg, state := writeConfig(t, `{"targets": {"a": {}, "b": {}}}`), t.TempDir()
	out, _, err := w.run(t, t.Context(), cfg, state, "--canary", "1")
	if ExitCode(err) != ExitParked {
		t.Fatalf("the first fleet: exit %d: %v\n%s", ExitCode(err), err, out)
	}
	_, id, _ := strings.Cut(out, "\nfleet ")
	id, _, _ = strings.Cut(id, " ")
	p := fakePauses(t, nil)
	later := clock.at.Add(2 * time.Hour)
	now = func() time.Time { return later.Add(p.total()) }
	// b parks at its own wait, so the fleet's exit code is that.
	out, errOut, err := w.run(t, t.Context(), cfg, state, "--resume", "--fleet", strings.TrimSpace(id), "--canary", "1", "--canary-wait", "10m")
	if !strings.Contains(errOut, "canary a is still done: starting the other 1 target\n") || !w.applied("b") {
		t.Errorf("%v\n%s\n%s", err, out, errOut)
	}
}

// When the look had no check to read, it doesn't say the canary is still done.
func TestCanaryWaitWithNothingToRead(t *testing.T) {
	w := newWaitTool()
	looking := false
	w.says = func(context.Context, *engine.Env) (bool, error) {
		if looking {
			return false, engine.ErrNoOutput
		}
		return true, nil
	}
	fakePauses(t, func(int) { looking = true })
	// The other targets run after the look, and their checks answer again.
	w.applyErr = func(target string) error {
		if target == "c" {
			looking = false
		}
		return nil
	}
	out, errOut, _ := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), "--canary", "2", "--canary-wait", "10m")
	if want := "canaries a, b have no check to read again: starting the other 1 target\n"; !strings.Contains(errOut, want) || strings.Contains(errOut, "still done") {
		t.Errorf("no %q in:\n%s\n%s", want, errOut, out)
	}
}

// With two canaries, only the one that had a check to read is said to be still done.
func TestCanaryWaitWithOneCanaryReadAndOneNot(t *testing.T) {
	w := newWaitTool()
	looking := false
	w.says = func(_ context.Context, env *engine.Env) (bool, error) {
		if looking && env.Target() == "b" {
			return false, engine.ErrNoOutput
		}
		return true, nil
	}
	fakePauses(t, func(int) { looking = true })
	out, errOut, _ := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), "--canary", "2", "--canary-wait", "10m")
	if want := "canary a is still done, canary b has no check to read again: starting the other 1 target\n"; !strings.Contains(errOut, want) {
		t.Errorf("no %q in:\n%s\n%s", want, errOut, out)
	}
}

// A long wait is said in the units it is written in, not in minutes.
func TestCanaryWaitSaysALongWait(t *testing.T) {
	w := newWaitTool()
	fakePauses(t, nil)
	_, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), "--canary", "1", "--canary-wait", "1d")
	if want := "canary a succeeded: waiting 1d, until "; err != nil || !strings.Contains(errOut, want) {
		t.Errorf("%v: no %q in:\n%s", err, want, errOut)
	}
	for d, want := range map[time.Duration]string{
		10 * time.Second: "10s", 90 * time.Second: "90s", 10 * time.Minute: "10m", time.Hour: "1h", 90 * time.Minute: "1h30m",
		24 * time.Hour: "1d", 36 * time.Hour: "36h", 14 * 24 * time.Hour: "14d", 24*time.Hour - 57*time.Second: "23h59m3s", time.Hour + 5*time.Second: "1h0m5s",
	} {
		if got := shortSpan(d); got != want {
			t.Errorf("%v is said as %q, want %q", d, got, want)
		}
	}
}

// The look uses the values the fleet was given, not the parameters' defaults.
func TestCanaryWaitLooksWithTheFleetsValues(t *testing.T) {
	w := newWaitTool()
	w.params = []Param{{Name: "want", Default: "v1"}}
	w.says = func(_ context.Context, env *engine.Env) (bool, error) { return env.Params()["want"] == "v2", nil }
	fakePauses(t, nil)
	out, errOut, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), append(canaryFlags, "--want", "v2")...)
	if err != nil || !w.applied("c") {
		t.Errorf("%v\n%s\n%s", err, out, errOut)
	}
}

// A canary that runs on a resume starts the wait again, whole. With only
// canaries of earlier runs, it counts from the last of them to end.
func TestCanaryWaitResumedWithTwoCanaries(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fails bool // b fails in the first fleet, and runs again on the resume
		want  time.Duration
	}{
		{"one runs again", true, 10 * time.Minute},
		{"both ran before", false, 6 * time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWaitTool()
			fails, broken := tt.fails, false
			w.says = func(_ context.Context, env *engine.Env) (bool, error) { return !broken || env.Target() != "a", nil }
			fakePauses(t, func(int) { broken = true })
			start, clock := now(), now
			var ahead time.Duration
			now = func() time.Time { return clock().Add(ahead) }
			// b ends 3m after a.
			w.applyErr = func(target string) error {
				if target != "b" {
					return nil
				}
				ahead = 3 * time.Minute
				if fails {
					return errors.New("no")
				}
				return nil
			}
			cfg, state := writeConfig(t, threeTargets), t.TempDir()
			flags := []string{"--canary", "2", "--canary-wait", "10m", "--concurrency", "1"}
			out, _, err := w.run(t, t.Context(), cfg, state, flags...)
			if ExitCode(err) != ExitFailed {
				t.Fatalf("the first fleet: %v\n%s", err, out)
			}
			_, id, _ := strings.Cut(out, "\nfleet ")
			id, _, _ = strings.Cut(id, " ")
			fails, broken, w.applyErr = false, false, nil
			p := fakePauses(t, nil)
			later := start.Add(7 * time.Minute)
			now = func() time.Time { return later.Add(p.total()) }
			out, errOut, err := w.run(t, t.Context(), cfg, state, append(flags, "--resume", "--fleet", strings.TrimSpace(id))...)
			if err != nil || p.total() != tt.want || !w.applied("c") {
				t.Errorf("paused %v, want %v: %v\n%s\n%s", p.total(), tt.want, err, out, errOut)
			}
		})
	}
}
