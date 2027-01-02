//go:build darwin || linux

package cli

import (
	"bufio"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/ptytest"
)

// On a real terminal, a "yes" typed before the question is shown is
// discarded, and an answer written the moment the question appears is kept,
// however fast it comes.
func TestTypeAheadDiscarded(t *testing.T) {
	for i := range 30 {
		controller, tty := ptytest.Open(t)
		go bufio.NewReader(controller).WriteTo(discardWriter{}) // drain the echo

		in := terminal(tty)
		if in == nil {
			t.Fatal("a pseudo-terminal doesn't count as a terminal")
		}
		if _, err := controller.WriteString("yes\n"); err != nil { // typed ahead
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond) // let it reach the terminal's input

		// The answer is written as soon as the question is, before the
		// engine starts reading.
		answer := func() { controller.WriteString("no\n") }
		r := &engine.Runner{Steps: []engine.Step{&engine.Gate{StepName: "destroy", Summary: "Deletes everything."}}}
		done := make(chan error)
		go func() {
			done <- r.Run(t.Context(), &engine.Env{Prompt: onQuestion{answer}, In: in})
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "not confirmed") {
				t.Fatalf("run %d: err = %v: the gate took the typed-ahead yes", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: the answer was lost; the run is still waiting", i)
		}
	}
}

// A revert by hand that stops at its first undo, a manual one, has changed
// nothing: the same command from a terminal goes through, and --resume doesn't.
func TestARevertStoppedAtItsFirstUndoSaysHowToGoOn(t *testing.T) {
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}}}}`)
	p.tool.a.done, p.tool.b.done = false, false
	tool := p.tool.systems()
	build := tool[0].Resources[0].Actions[0].Build
	tool[0].Resources[0].Actions[0].Build = func(v Values) ([]engine.Step, error) {
		steps, err := build(v)
		steps[0] = engine.Undo(steps[0], &fakeStep{name: "un-a"})
		steps[1] = engine.Undo(steps[1], &engine.Manual{StepName: "tell", Instruction: "tell them"})
		return steps, err
	}
	run := func(in io.Reader, prompt io.Writer, args ...string) error {
		t.Helper()
		root := New("tool", tool...)
		root.SetOut(discardWriter{})
		root.SetErr(prompt)
		root.SetIn(in)
		root.SetArgs(append([]string{"--state-dir", p.state, "--config", p.cfg, "--target", "prod", "s", "r", "ship"}, args...))
		return root.ExecuteContext(t.Context())
	}
	devNull, err := os.Open(os.DevNull) // not a terminal, as under cron
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	none := func(args ...string) error { return run(devNull, discardWriter{}, args...) }
	p.tool.c.applyErr = errors.New("boom")
	wantCode(t, none(), ExitFailed, "boom")
	id := regexp.MustCompile(`"run_id":"([^"]+)"`).FindStringSubmatch(p.mustRun("runs", "--output", "json"))[1]

	const again = "to go on from there, run the same command again from a terminal"
	for _, c := range []struct {
		flags []string
		hint  string
	}{{nil, again}, {[]string{"--non-interactive"}, again + ", without --non-interactive"}} {
		err := none(append([]string{"--revert", id}, c.flags...)...)
		wantCode(t, err, ExitNeedsPerson, "needs a person")
		if e, ok := errors.AsType[*exitError](err); !ok || e.hint != c.hint {
			t.Errorf("%q: %v", c.flags, err)
		}
	}
	// A question that got no answer is another failure, with nothing to add.
	err = run(strings.NewReader(""), discardWriter{}, "--revert", id)
	if e, ok := errors.AsType[*exitError](err); !ok || e.hint != "" || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("no answer: %v", err)
	}
	if err := none("--revert", id, "--resume"); err == nil {
		t.Error("--resume went through")
	}
	controller, tty := ptytest.Open(t)
	go bufio.NewReader(controller).WriteTo(discardWriter{})
	// --non-interactive refuses on a terminal too, which the hint says.
	wantCode(t, run(tty, discardWriter{}, "--revert", id, "--non-interactive"), ExitNeedsPerson, "needs a person")
	if err := run(tty, onQuestion{func() { controller.WriteString("yes\n") }}, "--revert", id); err != nil {
		t.Fatalf("the same command from a terminal: %v", err)
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// onQuestion calls answer as soon as a question is written.
type onQuestion struct{ answer func() }

func (q onQuestion) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "stops the run: ") {
		q.answer()
	}
	return len(p), nil
}
