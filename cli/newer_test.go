package cli

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

// newerWorld is a tool whose actions set the version of a service: rollback
// and deploy say with Touches which service, label says nothing, and release
// is made of deploy.
type newerWorld struct {
	t      *testing.T
	dir    string
	cfg    string
	now    map[string]string // the version of each service
	undos  int
	broken bool // the undo of a rollback fails
	flaky  bool // the second step of roll-and-check fails
	// without leaves deploy out, and untouched leaves out its Touches, as an
	// older or a newer version of the tool would.
	without, untouched bool
	all                bool // a service is one thing on every target
}

const newerConfig = `{"targets": {
  "prod": {},
  "staging": {},
  "sure": {"confirm": true},
  "hooked": {"webhook": "env:TEST_RUN_WEBHOOK"}
}}`

func newNewerWorld(t *testing.T) *newerWorld {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &newerWorld{t: t, dir: t.TempDir(), cfg: writeConfig(t, newerConfig), now: map[string]string{}}
}

type version struct {
	name, service, want string
	w                   *newerWorld
	undo                bool
}

func (v version) Name() string { return v.name }
func (v version) Check(context.Context, *engine.Env) (bool, error) {
	return v.w.now[v.service] == v.want, nil
}
func (v version) Apply(context.Context, *engine.Env) error {
	if v.undo {
		if v.w.broken {
			return errors.New("the undo is broken")
		}
		v.w.undos++
	}
	v.w.now[v.service] = v.want
	return nil
}

type smoke struct {
	w    *newerWorld
	done bool
}

func (*smoke) Name() string                                       { return "smoke" }
func (s *smoke) Check(context.Context, *engine.Env) (bool, error) { return s.done, nil }
func (s *smoke) Apply(context.Context, *engine.Env) error {
	if s.w.flaky {
		return errors.New("smoke test failed")
	}
	s.done = true
	return nil
}

func (w *newerWorld) service() []Touch {
	return []Touch{{What: "service", Param: "service", AllTargets: w.all}}
}

func (w *newerWorld) set(name, service, to, back string) engine.Step {
	return engine.Undo(version{name: name, service: service, want: to, w: w},
		version{name: "back-" + name, service: service, want: back, w: w, undo: true})
}

func (w *newerWorld) deploy() Action {
	a := Action{Name: "deploy", Params: []Param{{Name: "service", Required: true}, {Name: "version", Required: true}}, Touches: w.service(),
		Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{w.set("ship", v["service"], v["version"], "v42")}, nil
		}}
	if w.untouched {
		a.Touches = nil
	}
	return a
}

func (w *newerWorld) systems() []System {
	params := []Param{{Name: "service", Required: true}, {Name: "good", Required: true}}
	actions := []Action{
		{Name: "rollback", Params: params, Touches: w.service(), Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{w.set("roll-back", v["service"], v["good"], "v42")}, nil
		}},
		{Name: "roll-and-check", Params: params, Touches: w.service(), Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{w.set("roll-back", v["service"], v["good"], "v42"), &smoke{w: w}}, nil
		}},
		{Name: "label", Params: params, Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{w.set("label", "label "+v["service"], v["good"], "")}, nil
		}},
	}
	if !w.without {
		use := Use{Path: "s r deploy", Action: w.deploy}
		actions = append(actions, w.deploy(), Action{Name: "release", Uses: []Use{use}, Params: params,
			Build: func(v Values) ([]engine.Step, error) {
				return use.Steps(v, "it", Values{"service": v["service"], "version": v["good"]})
			}})
	}
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: actions}}}}
}

func (w *newerWorld) exec(in string, args ...string) (string, string, error) {
	w.t.Helper()
	return execute(w.t.Context(), w.dir, w.systems(), strings.NewReader(in), append([]string{"--config", w.cfg}, args...)...)
}

// ran runs args, which must succeed, and returns the run's ID.
func (w *newerWorld) ran(args ...string) string {
	w.t.Helper()
	out, errOut, err := w.exec("", append(args, "--output", "json")...)
	if err != nil {
		w.t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
	}
	return runIDOf(w.t, out)
}

func (w *newerWorld) rollback(service, good string, extra ...string) string {
	w.t.Helper()
	return w.ran(append([]string{"s", "r", "rollback", "--service", service, "--good", good}, extra...)...)
}

// revert reverts a rollback of checkout to v41.
func (w *newerWorld) revert(id string, extra ...string) (string, string, error) {
	w.t.Helper()
	return w.exec("", append([]string{"s", "r", "rollback", "--service", "checkout", "--good", "v41", "--revert", id}, extra...)...)
}

// asks checks that the revert stops to ask, names each of want, and changes
// nothing.
func (w *newerWorld) asks(id string, want []string, extra ...string) {
	w.t.Helper()
	before, undos := w.now["checkout"], w.undos
	out, errOut, err := w.revert(id, extra...)
	if ExitCode(err) != ExitNeedsPerson {
		w.t.Fatalf("the revert: %v (exit %d)\n%s\n%s", err, ExitCode(err), out, errOut)
	}
	for _, s := range append([]string{"Newer changes to what run " + id[:8] + " touched are still there:"}, want...) {
		if !strings.Contains(out+errOut, s) {
			w.t.Errorf("no %q in:\n%s\n%s", s, out, errOut)
		}
	}
	if w.now["checkout"] != before || w.undos != undos {
		w.t.Errorf("something was changed: checkout %s, %d undos", w.now["checkout"], w.undos)
	}
}

// quiet checks that the revert goes through without a question.
func (w *newerWorld) quiet(id string, extra ...string) string {
	w.t.Helper()
	out, errOut, err := w.revert(id, append(extra, "--non-interactive")...)
	if err != nil || strings.Contains(out+errOut, "Newer changes") {
		w.t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	return out + errOut
}

// An undo of an old run asks before it takes a newer run's change away.
func TestARevertAsksAboutNewerChanges(t *testing.T) {
	w := newNewerWorld(t)
	by := "s r rollback by " + engine.Operator() + " at "
	r1 := w.rollback("checkout", "v41")
	r2 := w.rollback("checkout", "v40")
	want := []string{"run " + r2[:8] + ", " + by, " UTC, with good=v40 service=checkout; shares service checkout\n",
		"Undoing run " + r1[:8] + " may take those changes away."}
	w.asks(r1, want, "--non-interactive")

	// A dry run and a plan say it, and change nothing.
	for _, extra := range [][]string{{"--dry-run"}, {"--plan", filepath.Join(t.TempDir(), "plan.json")}} {
		out, errOut, err := w.revert(r1, extra...)
		if err != nil || !strings.Contains(out, "would-ask") || !strings.Contains(out, "run "+r2[:8]+", "+by) || w.undos != 0 {
			t.Errorf("%v: %v\n%s\n%s", extra, err, out, errOut)
		}
	}
	// A JSON reader gets the usual ask event.
	out, _, _ := w.revert(r1, "--non-interactive", "--output", "json")
	if !strings.Contains(out, `"event":"ask"`) || !strings.Contains(out, "Newer changes to what run "+r1[:8]) {
		t.Errorf("json:\n%s", out)
	}
	// Answered no: nothing is changed.
	if _, _, err := w.exec("no\n", "s", "r", "rollback", "--service", "checkout", "--good", "v41", "--revert", r1); err == nil || w.undos != 0 {
		t.Errorf("answered no: %v, %d undos", err, w.undos)
	}
	// --yes passes it, and says it all the same.
	_, errOut, err := w.revert(r1, "--yes")
	if err != nil || w.now["checkout"] != "v42" || !strings.Contains(errOut, "run "+r2[:8]+", "+by) {
		t.Errorf("--yes: %v, checkout %s\n%s", err, w.now["checkout"], errOut)
	}
}

// On a target that asks for a yes, the question comes first and the target's
// gate still follows it.
func TestARevertAsksAboutNewerChangesBeforeTheTargetsGate(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41", "--target", "sure", "--yes")
	w.rollback("checkout", "v40", "--target", "sure", "--yes")
	_, errOut, err := w.exec("yes\nyes\n", "--target", "sure", "s", "r", "rollback", "--service", "checkout", "--good", "v41", "--revert", r1)
	newer, gate := strings.Index(errOut, "Newer changes"), strings.Index(errOut, "Undo run ")
	if err != nil || w.undos != 1 || newer < 0 || gate < newer {
		t.Errorf("%v, %d undos\n%s", err, w.undos, errOut)
	}
}

// Any action that touches the thing counts, a process made of one too.
func TestARevertAsksAboutAnotherActionsChange(t *testing.T) {
	for _, action := range []string{"deploy", "release"} {
		t.Run(action, func(t *testing.T) {
			w := newNewerWorld(t)
			r1 := w.rollback("checkout", "v41")
			param := "--version"
			if action == "release" {
				param = "--good"
			}
			r2 := w.ran("s", "r", action, "--service", "checkout", param, "v40")
			w.asks(r1, []string{"run " + r2[:8] + ", s r " + action, "shares service checkout"}, "--non-interactive")
		})
	}
}

// A value is compared as the lock compares it: without case.
func TestARevertAsksAboutTheSameValueInAnotherCase(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	r2 := w.rollback("Checkout", "v40")
	w.asks(r1, []string{"run " + r2[:8], "service=Checkout"}, "--non-interactive")
}

// Only the newest three are named, and the rest counted.
func TestARevertCountsTheNewerRunsItDoesNotName(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	ids := []string{}
	for _, v := range []string{"v40", "v39", "v38", "v37", "v36"} {
		ids = append(ids, w.rollback("checkout", v))
	}
	out, errOut, _ := w.revert(r1, "--non-interactive")
	got := out + errOut
	for i, id := range ids {
		if strings.Contains(got, "run "+id[:8]) != (i >= 2) {
			t.Errorf("run %d named wrongly:\n%s", i, got)
		}
	}
	if !strings.Contains(got, "and 2 more") {
		t.Errorf("not counted:\n%s", got)
	}
}

// No question when nothing newer is in the way.
func TestARevertIsQuietWithoutANewerChange(t *testing.T) {
	for name, setup := range map[string]func(*newerWorld) string{
		"the later run was undone": func(w *newerWorld) string {
			r1 := w.rollback("checkout", "v41")
			r2 := w.rollback("checkout", "v40")
			w.ran("s", "r", "rollback", "--service", "checkout", "--good", "v40", "--revert", r2)
			w.now["checkout"] = "v41"
			return r1
		},
		"the later run found it done": func(w *newerWorld) string {
			r1 := w.rollback("checkout", "v41")
			w.ran("s", "r", "deploy", "--service", "checkout", "--version", "v41")
			return r1
		},
		"another service": func(w *newerWorld) string {
			r1 := w.rollback("checkout", "v41")
			w.rollback("search", "v40")
			return r1
		},
		"another target": func(w *newerWorld) string {
			r1 := w.rollback("checkout", "v41")
			w.rollback("checkout", "v40", "--target", "staging")
			w.now["checkout"] = "v41"
			return r1
		},
		"an older run": func(w *newerWorld) string {
			w.rollback("checkout", "v40")
			return w.rollback("checkout", "v41")
		},
		"an older run whose log was written since": func(w *newerWorld) string {
			w.rollback("checkout", "v40")
			r1 := w.rollback("checkout", "v41")
			w.now["checkout"] = "v40"
			w.rollback("checkout", "v40") // found done
			w.now["checkout"] = "v41"
			return r1
		},
		"an action without Touches": func(w *newerWorld) string {
			r1 := w.rollback("checkout", "v41")
			w.ran("s", "r", "label", "--service", "checkout", "--good", "v40")
			return r1
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNewerWorld(t)
			w.quiet(setup(w))
			if w.now["checkout"] != "v42" {
				t.Errorf("checkout runs %s", w.now["checkout"])
			}
		})
	}
}

// auditOf is the audit log of the runs of s r deploy of checkout.
func auditOf(t *testing.T, dir, action string) string {
	t.Helper()
	var found string
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "audit.jsonl" && strings.Contains(path, action) {
			found = path
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no audit log of %s", action)
	}
	return found
}

// A history that can't be read is not a yes; an action without Touches reads
// no other log.
func TestARevertStopsOnAHistoryItCannotRead(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	l1 := w.ran("s", "r", "label", "--service", "checkout", "--good", "a")
	w.ran("s", "r", "deploy", "--service", "checkout", "--version", "v40")
	log := auditOf(t, w.dir, "deploy")
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), log); err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{{"--yes"}, {"--dry-run"}} {
		if _, errOut, err := w.revert(r1, extra...); err == nil || w.undos != 0 {
			t.Errorf("%v: %v, %d undos\n%s", extra, err, w.undos, errOut)
		}
	}
	if _, errOut, err := w.exec("", "s", "r", "label", "--service", "checkout", "--good", "a", "--revert", l1); err != nil {
		t.Errorf("an action without Touches: %v\n%s", err, errOut)
	}
}

// A run logged before the action said what it touches gives no value to tell
// apart: it is asked about, saying so.
func TestARevertAsksWhenTheValueIsUnknown(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	w.untouched = true
	r2 := w.ran("s", "r", "deploy", "--service", "checkout", "--version", "v40")
	w.untouched = false
	// The line has no value for the service at all.
	log := auditOf(t, w.dir, "deploy")
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte(strings.ReplaceAll(string(data), `"service":"checkout",`, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	w.asks(r1, []string{"run " + r2[:8], "shares service (value unknown, so it may be the same one)"}, "--non-interactive")
}

// An action the tool no longer has gets a note, only where it could matter,
// and no question.
func TestARevertNotesTheHistoryOfAGoneAction(t *testing.T) {
	const note = "note: the history of s r deploy, an action this tool no longer has, wasn't looked at"
	for name, tc := range map[string]struct {
		target    []string
		all, said bool
	}{
		"same target":                {nil, false, true},
		"another target":             {[]string{"--target", "staging"}, false, false},
		"a thing of every target is": {[]string{"--target", "staging"}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNewerWorld(t)
			w.all = tc.all
			r1 := w.rollback("checkout", "v41")
			w.ran(append([]string{"s", "r", "deploy", "--service", "checkout", "--version", "v40"}, tc.target...)...)
			w.without, w.now["checkout"] = true, "v41"
			if got := w.quiet(r1); strings.Contains(got, note) != tc.said {
				t.Errorf("note said %v:\n%s", !tc.said, got)
			}
		})
	}
	// Runs older than the one undone say nothing.
	w := newNewerWorld(t)
	w.ran("s", "r", "deploy", "--service", "checkout", "--version", "v40")
	r1 := w.rollback("checkout", "v41")
	w.without = true
	if got := w.quiet(r1); strings.Contains(got, note) {
		t.Errorf("noted an older run:\n%s", got)
	}
}

// A resume of a revert whose question was passed isn't asked again, unless a
// newer run has come since.
func TestAResumeOfARevertAsksOnlyAboutWhatIsNew(t *testing.T) {
	setup := func(t *testing.T) (*newerWorld, string, string) {
		w := newNewerWorld(t)
		r1 := w.rollback("checkout", "v41")
		r2 := w.rollback("checkout", "v40")
		w.broken = true
		if _, errOut, err := w.revert(r1, "--yes"); ExitCode(err) != ExitFailed {
			t.Fatalf("the revert: %v\n%s", err, errOut)
		}
		w.broken = false
		return w, r1, r2
	}
	t.Run("nothing new", func(t *testing.T) {
		w, r1, _ := setup(t)
		w.quiet(r1, "--resume")
	})
	t.Run("the newer run was undone since", func(t *testing.T) {
		w, r1, r2 := setup(t)
		w.ran("s", "r", "rollback", "--service", "checkout", "--good", "v40", "--revert", r2)
		w.now["checkout"] = "v41"
		w.quiet(r1, "--resume")
	})
	t.Run("another came since", func(t *testing.T) {
		w, r1, _ := setup(t)
		r3 := w.rollback("checkout", "v39")
		w.asks(r1, []string{"run " + r3[:8]}, "--resume", "--non-interactive")
		if _, errOut, err := w.revert(r1, "--resume", "--yes"); err != nil || w.now["checkout"] != "v42" {
			t.Errorf("--yes: %v, checkout %s\n%s", err, w.now["checkout"], errOut)
		}
	})
}

// A plan of a revert made before the newer run doesn't say it, so it isn't
// applied.
func TestApplyOfARevertPlanRefusesANewerChange(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	plan := filepath.Join(t.TempDir(), "plan.json")
	as(t, "alice")
	if _, errOut, err := w.revert(r1, "--plan", plan); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	as(t, "bob")
	if _, errOut, err := w.exec("", "plan", "approve", plan); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	r2 := w.rollback("checkout", "v40")
	_, _, err := w.exec("", "apply", plan, "--yes")
	wantCode(t, err, ExitPlanRefused, "run "+r2[:8]+" changed since what run "+r1[:8]+" touched")
	if w.undos != 0 {
		t.Error("it was applied")
	}
}

// A newer run that comes between the look and the lock stops the revert.
func TestARevertLooksAgainUnderTheLock(t *testing.T) {
	w := newNewerWorld(t)
	r1 := w.rollback("checkout", "v41")
	w.rollback("checkout", "v40")
	// With --yes the question is printed before the lock is taken.
	said := &onFirst{text: "Newer changes", do: func() { w.rollback("checkout", "v39") }}
	root := New("tool", w.systems()...)
	root.SetOut(io.Discard)
	root.SetErr(said)
	root.SetArgs([]string{"--state-dir", w.dir, "--config", w.cfg, "s", "r", "rollback", "--service", "checkout", "--good", "v41", "--revert", r1, "--yes"})
	err := root.ExecuteContext(t.Context())
	wantCode(t, err, ExitLocked, "the newer changes to what run "+r1[:8]+" touched changed while this revert was starting")
	if w.undos != 0 || w.now["checkout"] != "v39" {
		t.Errorf("%d undos, checkout %s", w.undos, w.now["checkout"])
	}
}

// onFirst calls do when text is first written to it.
type onFirst struct {
	text string
	do   func()
	done bool
}

func (o *onFirst) Write(p []byte) (int, error) {
	if !o.done && strings.Contains(string(p), o.text) {
		o.done = true
		o.do()
	}
	return len(p), nil
}

// An automatic undo after a failed resume doesn't start over a newer run's
// change: the --yes the run was given doesn't answer for it.
func TestUndoOnFailureDoesNotTakeAwayANewerChange(t *testing.T) {
	var sent []string
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, string(body))
	}))
	defer hook.Close()
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	w := newNewerWorld(t)
	forward := []string{"--target", "hooked", "s", "r", "roll-and-check", "--service", "checkout", "--good", "v41", "--yes", "--output", "json"}
	w.flaky = true
	out, _, err := w.exec("", forward...)
	wantCode(t, err, ExitFailed, "smoke test failed")
	id := runIDOf(t, out)
	r2 := w.rollback("checkout", "v40", "--target", "hooked")
	sent = nil

	out, errOut, err := w.exec("", append(forward, "--resume", "--undo-on-failure")...)
	wantCode(t, err, ExitFailed, "nothing was undone: run "+r2[:8]+" changed since what run "+id[:8]+" touched; to undo it anyway: --revert "+id)
	if w.undos != 0 || w.now["checkout"] != "v40" {
		t.Errorf("%d undos, checkout %s", w.undos, w.now["checkout"])
	}
	if !strings.Contains(errOut, "Newer changes to what run "+id[:8]) {
		t.Errorf("stderr:\n%s", errOut)
	}
	if !strings.Contains(out, `"event":"ask"`) || !strings.Contains(out, "nothing was undone") {
		t.Errorf("json:\n%s", out)
	}
	if got := strings.Join(sent, "\n"); !strings.Contains(got, "not started: nothing was undone") {
		t.Errorf("webhook:\n%s", got)
	}
	// The run is as a failed run without the flag: it can be resumed.
	w.flaky = false
	if out, errOut, err := w.exec("", append(forward, "--resume")...); err != nil {
		t.Errorf("resume: %v\n%s\n%s", err, out, errOut)
	}
}
