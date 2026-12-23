package engine

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/internal/cred"
)

// reading is a LiveText that says what *says holds and counts its calls.
func reading(calls *int, says *string) *LiveText {
	return TextFrom(func(context.Context, *Env) (string, error) {
		*calls++
		return *says, nil
	})
}

// askedText runs r, answering answer, and returns the text of its ask events
// and what the prompt showed.
func askedText(t *testing.T, r *Runner, answer string) (text, prompt string, err error) {
	t.Helper()
	var events []Event
	var out bytes.Buffer
	err = r.Run(t.Context(), &Env{In: strings.NewReader(answer), Prompt: &out, Events: collect(&events)})
	for _, e := range events {
		if e.Event == "ask" {
			text += e.Text
		}
	}
	return text, out.String(), err
}

func TestGateMeasuredText(t *testing.T) {
	for _, tt := range []struct {
		name string
		gate Gate
		want string
	}{
		{"alone, with no plan", Gate{}, "lag 3 s"},
		{"after the summary", Gate{Summary: "Fail over."}, "Fail over.\nlag 3 s"},
		{"with the plan", Gate{Summary: "Fail over.", Plan: true}, "Fail over.\nlag 3 s\n\nwould-apply change"},
		{"plan, no summary", Gate{Plan: true}, "lag 3 s\n\nwould-apply change"},
	} {
		calls, says := 0, "lag 3 s"
		tt.gate.StepName, tt.gate.Measured = "go", reading(&calls, &says)
		change := &fakeStep{name: "change"}
		text, prompt, err := askedText(t, runner(t, &tt.gate, change), "yes\n")
		if err != nil || text != tt.want || calls != 1 {
			t.Errorf("%s: %d calls, text %q, %v; want %q", tt.name, calls, text, err, tt.want)
		}
		if !strings.Contains(prompt, "    lag 3 s\n") {
			t.Errorf("%s: prompt:\n%s", tt.name, prompt)
		}
	}
}

// A gate with a measured text asks without the plan unless it wants one: the
// plan's checks don't run.
func TestGateMeasuredTextRunsNoPlan(t *testing.T) {
	calls, says := 0, ""
	change := &fakeStep{name: "change"}
	text, _, err := askedText(t, runner(t, &Gate{StepName: "go", Measured: reading(&calls, &says)}, change), "no\n")
	if !errors.Is(err, ErrRefused) || text != "the text read to show here is empty" || change.checks != 0 {
		t.Errorf("text %q, %d checks, %v", text, change.checks, err)
	}
}

// The text is read after the plan's checks, which can take a while.
func TestGateMeasuredTextIsReadAfterThePlan(t *testing.T) {
	change := &fakeStep{name: "change"}
	g := &Gate{StepName: "go", Plan: true, Measured: TextFrom(func(context.Context, *Env) (string, error) {
		if change.checks == 0 {
			return "read before the plan", nil
		}
		return "read after it", nil
	})}
	if text, _, err := askedText(t, runner(t, g, change), "yes\n"); err != nil || !strings.HasPrefix(text, "read after it") {
		t.Errorf("text %q, %v", text, err)
	}
}

// A read that fails, by an error or its own time limit, says so where the
// text would be, and the gate still asks.
func TestGateMeasuredTextThatCantBeRead(t *testing.T) {
	hangs := func(ctx context.Context, _ *Env) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
		<-ctx.Done()
		return "Replica lag: 0 s", ctx.Err()
	}
	for name, tt := range map[string]struct {
		text *LiveText
		want string
	}{
		"error": {TextFrom(func(context.Context, *Env) (string, error) {
			return "Replica lag: 0 s", errors.New("the query returned NULL")
		}), "Fail over.\ncouldn't read the text to show here: the query returned NULL"},
		"no answer": {TextFrom(hangs), "Fail over.\ncouldn't read the text to show here: context deadline exceeded"},
		"empty": {TextFrom(func(context.Context, *Env) (string, error) {
			return "", nil
		}), "Fail over.\nthe text read to show here is empty"},
		"only blank lines": {TextFrom(func(context.Context, *Env) (string, error) {
			return " \n\n", nil
		}), "Fail over.\nthe text read to show here is empty"},
		"no function": {&LiveText{}, "Fail over.\ncouldn't read the text to show here: the gate's LiveText has no function: make it with engine.TextFrom"},
	} {
		change := &fakeStep{name: "change"}
		g := &Gate{StepName: "go", Summary: "Fail over.", Measured: tt.text}
		text, prompt, err := askedText(t, runner(t, g, change), "yes\n")
		if err != nil || text != tt.want || change.applies != 1 || !strings.Contains(prompt, "Proceed?") {
			t.Errorf("%s: text %q, applies %d, %v", name, text, change.applies, err)
		}
	}
}

// A run cancelled while the text is read stops: it doesn't ask.
func TestGateMeasuredTextCancelled(t *testing.T) {
	for _, dry := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		change := &fakeStep{name: "change"}
		g := &Gate{StepName: "go", Measured: TextFrom(func(ctx context.Context, _ *Env) (string, error) {
			cancel()
			return "", ctx.Err()
		})}
		var events []Event
		var prompt bytes.Buffer
		err := runner(t, g, change).Run(ctx, &Env{DryRun: dry, In: strings.NewReader("yes\n"), Prompt: &prompt, Events: collect(&events)})
		if !errors.Is(err, context.Canceled) || change.applies != 0 || strings.Contains(prompt.String(), "Proceed?") {
			t.Errorf("dry %v: %v, applies %d, prompt %q", dry, err, change.applies, prompt.String())
		}
		for _, e := range events {
			if e.Event == "ask" || e.Result == WouldAsk {
				t.Errorf("dry %v: asked: %+v", dry, e)
			}
		}
	}
}

func TestGateMeasuredTextDryRun(t *testing.T) {
	calls, says := 0, "lag 3 s"
	for summary, want := range map[string]string{"": "lag 3 s", "Fail over.": "Fail over.\nlag 3 s"} {
		var events []Event
		r := runner(t, &Gate{StepName: "go", Summary: summary, Plan: true, Measured: reading(&calls, &says)}, &fakeStep{name: "change"})
		if err := r.Run(t.Context(), &Env{DryRun: true, Events: collect(&events)}); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, e := range events {
			if e.Result == WouldAsk {
				got = e.Text
			}
		}
		if got != want {
			t.Errorf("would-ask text %q, want %q", got, want)
		}
	}
}

// The text is read only when it will be shown: not by --yes, not by a run
// that can't ask, and not for a gate a resumed run has passed. It is read
// again each time the gate asks.
func TestGateMeasuredTextIsReadOnlyToBeShown(t *testing.T) {
	calls, says := 0, "lag 3 s"
	gate := &Gate{StepName: "go", Measured: reading(&calls, &says)}
	if err := runner(t, gate, &fakeStep{name: "change"}).Run(t.Context(), &Env{Yes: true}); err != nil || calls != 0 {
		t.Errorf("--yes: %d calls, %v", calls, err)
	}
	if err := runner(t, gate).Run(t.Context(), &Env{}); !errors.Is(err, ErrNeedsPerson) || calls != 0 {
		t.Errorf("can't ask: %d calls, %v", calls, err)
	}

	change := &fakeStep{name: "change", applyErr: errors.New("boom")}
	r := runner(t, gate, change)
	if _, _, err := askedText(t, r, "no\n"); !errors.Is(err, ErrRefused) || calls != 1 {
		t.Fatalf("refused: %d calls, %v", calls, err)
	}
	r.Resume, says = true, "lag 90 s"
	if text, _, err := askedText(t, r, "yes\n"); err == nil || text != "lag 90 s" || calls != 2 {
		t.Fatalf("asked again: %d calls, %q, %v", calls, text, err)
	}
	change.applyErr = nil
	if _, _, err := askedText(t, r, ""); err != nil || calls != 2 {
		t.Errorf("past the gate: %d calls, %v", calls, err)
	}
}

// A gate inside a used action reads with that action's own values.
func TestGateMeasuredTextSeesItsScopesParams(t *testing.T) {
	g := &Gate{StepName: "go", Measured: TextFrom(func(_ context.Context, env *Env) (string, error) {
		return "standby " + env.Params()["host"], nil
	})}
	steps := Scope("inner", "db replica rebuild", "1", map[string]string{"host": "h2"}, []Step{g})
	r := runner(t, steps...)
	r.Params = map[string]string{"host": "h1"}
	if text, _, err := askedText(t, r, "yes\n"); err != nil || text != "standby h2" {
		t.Errorf("text %q, %v", text, err)
	}
}

// A credential the run holds is taken out of the text, on the prompt and in
// both events.
func TestGateMeasuredTextNeverHoldsTheCredential(t *testing.T) {
	for _, dry := range []bool{false, true} {
		v := &vault{}
		step := &credStep{name: "connect", v: v, path: "database/creds/app", inCheck: true}
		calls, says := 0, "connected with s3cr3t-pw"
		r := runner(t, step, &Gate{StepName: "go", Measured: reading(&calls, &says)})
		r.RevokeCredential = v.revoke
		var out bytes.Buffer
		var events []Event
		if err := r.Run(t.Context(), &Env{Out: io.Discard, Prompt: &out, In: strings.NewReader("yes\n"), DryRun: dry, Events: collect(&events)}); err != nil {
			t.Fatal(err)
		}
		all := out.String()
		for _, e := range events {
			all += e.Text
		}
		if strings.Contains(all, "s3cr3t-pw") || !strings.Contains(all, "connected with [redacted]") {
			t.Errorf("dry %v:\n%s", dry, all)
		}
	}
}

// A gate handed to another person shows the text to the one running it, and
// keeps it out of the audit log.
func TestHandedOffGateShowsTheMeasuredText(t *testing.T) {
	h := newHandoffRun(t, true)
	calls, says := 0, "lag 3 s"
	h.r.Steps[0] = &Gate{StepName: "promote", Summary: "Go live.", Measured: reading(&calls, &says)}
	var events []Event
	err := h.r.Run(t.Context(), &Env{Out: &h.out, Prompt: &h.out, Events: collect(&events)})
	if !Awaited(err) || calls != 1 {
		t.Fatalf("%d calls, %v", calls, err)
	}
	if !strings.Contains(h.out.String(), "    Go live.\n    lag 3 s\n") {
		t.Errorf("prompt:\n%s", h.out.String())
	}
	var asked string
	for _, e := range events {
		if e.Event == "ask" {
			asked = e.Text
		}
	}
	if asked != "Go live.\nlag 3 s" {
		t.Errorf("ask event %q", asked)
	}
	for _, rec := range readAuditAll(t, h.r.AuditPath) {
		if strings.Contains(rec.Error+rec.Who, "lag 3") {
			t.Errorf("the audit holds the text: %+v", rec)
		}
	}
	// Answered since: the run goes on without reading it again.
	h.answer(events[0].RunID, map[string]any{"result": "confirmed", "user": "dana"})
	h.r.Resume = true
	if err := h.run(t.Context()); err != nil || calls != 1 {
		t.Errorf("after the answer: %d calls, %v", calls, err)
	}
}

// A long text is cut as a step's changes are.
func TestGateMeasuredTextIsCut(t *testing.T) {
	calls, says := 0, strings.Repeat("x\n", 100)+strings.Repeat("y", 500)
	text, _, err := askedText(t, runner(t, &Gate{StepName: "go", Measured: reading(&calls, &says)}), "yes\n")
	if err != nil || strings.Count(text, "\n") != maxChangeLines-1 || !strings.HasSuffix(text, "more lines not shown]") {
		t.Errorf("%d lines, %v", strings.Count(text, "\n")+1, err)
	}
}

// A credential made for the run is taken out of the text while it is whole:
// before the text is cut, and before a prompt indents its lines. So in a text
// and in a read error, asked, dry-run and handed off.
func TestGateMeasuredTextIsRedactedBeforeItIsCutOrIndented(t *testing.T) {
	const prefix = "couldn't read the text to show here: "
	for name, secret := range map[string]string{
		"several lines":  "-----BEGIN KEY-----\nMIIEvAIBADAN\nc2VjcmV0LWtleQ\n-----END KEY-----",
		"across the cut": "s3cr3t-pw",
	} {
		data, err := json.Marshal(map[string]string{"private_key": secret})
		if err != nil {
			t.Fatal(err)
		}
		for _, fails := range []bool{false, true} {
			pad := ""
			if name == "across the cut" {
				pad = strings.Repeat("a", maxChangeLine-4)
				if fails {
					pad = pad[len(prefix):]
				}
			}
			read := TextFrom(func(ctx context.Context, _ *Env) (string, error) {
				c, err := cred.From(ctx).Get(ctx, "database/creds/app", func(context.Context) (*cred.Cred, error) {
					return &cred.Cred{ID: "lease-1", Data: data, Revoke: func(context.Context) error { return nil }}, nil
				})
				if err != nil {
					return "", err
				}
				says := pad + strings.Join(c.Values(), "")
				if fails {
					return "", errors.New(says)
				}
				return says, nil
			})
			for _, way := range []string{"asked", "dry run", "handed off"} {
				var out bytes.Buffer
				var events []Event
				env := &Env{Out: io.Discard, Prompt: &out, In: strings.NewReader("yes\n"), DryRun: way == "dry run", Events: collect(&events)}
				var r *Runner
				if way == "handed off" {
					r = newHandoffRun(t, true).r
					r.Steps[0] = &Gate{StepName: "promote", Measured: read}
				} else {
					r = runner(t, &Gate{StepName: "go", Measured: read})
				}
				if err := r.Run(t.Context(), env); err != nil && !(way == "handed off" && Awaited(err)) {
					t.Fatalf("%s, %s: %v", name, way, err)
				}
				all := out.String()
				for _, e := range events {
					all += e.Text + "\n"
				}
				if strings.Contains(all, "s3cr") || strings.Contains(all, "MIIEv") || strings.Contains(all, "c2VjcmV0") || !strings.Contains(all, "[red") {
					t.Errorf("%s, fails %v, %s:\n%s", name, fails, way, all)
				}
			}
		}
	}
}

// A run cancelled while a handed-off gate reads its text stops: it doesn't ask
// the other person.
func TestHandedOffGateMeasuredTextCancelled(t *testing.T) {
	h := newHandoffRun(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	h.r.Steps[0] = &Gate{StepName: "promote", Measured: TextFrom(func(ctx context.Context, _ *Env) (string, error) {
		cancel()
		return "", ctx.Err()
	})}
	var events []Event
	err := h.r.Run(ctx, &Env{Out: &h.out, Prompt: &h.out, Events: collect(&events)})
	if !errors.Is(err, context.Canceled) || strings.Contains(h.out.String(), "awaiting") {
		t.Errorf("%v\n%s", err, h.out.String())
	}
	for _, e := range events {
		if e.Event == "ask" {
			t.Errorf("asked: %+v", e)
		}
	}
	for _, rec := range readAuditAll(t, h.r.AuditPath) {
		if rec.Result == Awaiting {
			t.Errorf("the audit says it awaits: %+v", rec)
		}
	}
}
