package engine

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/internal/cred"
)

// The runes of the values below are in nothing else a run writes, so any one
// of them in an output is a part of a value.
const valueRunes = "ψωξζλθβγδηκμπρστυφ"

var values = map[string]string{
	"one line":         "ψωξζλθβγδηκμ",
	"three lines":      "ψωξζλθ\nβγδηκμ\nπρστυφ",
	"CRLF":             "ψωξζλθ\r\nβγδηκμ\r\nπρστυφ",
	"trailing newline": "ψωξζλθβγδηκμ\n",
}

// befores put a value on both sides of each cut of what a step says.
func befores() map[string]string {
	m := map[string]string{"first": "", "after text": "connected with "}
	for name, n := range map[string]int{"byte 190": 190, "byte 199": 199} {
		m[name] = strings.Repeat("a", n)
	}
	for name, n := range map[string]int{"line 28": 27, "line 29": 28} {
		m[name] = strings.Repeat("x\n", n)
	}
	return m
}

// telling is a step with a credential whose value it lets into what it says:
// its Describe, the error of its Check or Apply, or what it writes.
type telling struct {
	secret                       string
	describe                     string // the text before the value
	describeErr, checkErr, apply bool
	writes                       bool
	trims                        bool // the text ends before the value's line end
}

func (*telling) Name() string { return "tell" }

func (s *telling) value(ctx context.Context) (string, error) {
	data, err := json.Marshal(map[string]string{"password": s.secret})
	if err != nil {
		return "", err
	}
	_, err = cred.From(ctx).Get(ctx, "database/creds/app", func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease-1", Data: data, Revoke: func(context.Context) error { return nil }}, nil
	})
	says := s.describe + s.secret
	if s.trims {
		says = strings.TrimSpace(says)
	}
	return says, err
}

func (s *telling) Check(ctx context.Context, _ *Env) (bool, error) {
	says, err := s.value(ctx)
	if err == nil && s.checkErr {
		err = errors.New(says)
	}
	return false, err
}

func (s *telling) Apply(ctx context.Context, env *Env) error {
	says, err := s.value(ctx)
	if err != nil {
		return err
	}
	if s.writes {
		io.WriteString(env.Out, says+"\n")
	}
	if s.apply {
		return errors.New(says)
	}
	return nil
}

func (s *telling) Describe(ctx context.Context, _ *Env) (string, error) {
	says, err := s.value(ctx)
	if err == nil && s.describeErr {
		return "", errors.New(says)
	}
	return says, err
}

// shown runs r and returns all of what it showed and kept: the prompt, the
// output, the events, the error and the history.
func shown(t *testing.T, r *Runner, env Env, answer string) string {
	t.Helper()
	var events []Event
	var out bytes.Buffer
	env.In, env.Out, env.Prompt, env.Events = strings.NewReader(answer), &out, &out, collect(&events)
	if err := r.Run(t.Context(), &env); err != nil {
		out.WriteString(err.Error())
	}
	for _, e := range events {
		out.WriteString("\n" + e.Text + e.Changes + e.Error)
	}
	audit, err := os.ReadFile(r.AuditPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	out.Write(audit)
	return out.String()
}

func TestNoPartOfACredentialShows(t *testing.T) {
	kinds := map[string]telling{
		"Describe":         {},
		"Describe's error": {describeErr: true},
		"a check's error":  {checkErr: true},
		"a step's error":   {apply: true},
		"a step's output":  {writes: true},
	}
	runs := map[string]struct {
		gate   *Gate
		env    Env
		answer string
	}{
		"gate with a plan":       {gate: &Gate{StepName: "go", Summary: "Fail over.", Plan: true}, answer: "yes\n"},
		"gate without a summary": {gate: &Gate{StepName: "go"}, answer: "yes\n"},
		"dry run":                {gate: &Gate{StepName: "go", Plan: true}, env: Env{DryRun: true}},
		"yes":                    {gate: &Gate{StepName: "go", Plan: true}, env: Env{Yes: true}},
	}
	for kind, step := range kinds {
		for run, how := range runs {
			t.Run(kind+", "+run, func(t *testing.T) {
				t.Parallel()
				for value, secret := range values {
					for where, before := range befores() {
						s := step
						s.secret, s.describe = secret, before
						all := shown(t, runner(t, how.gate, &s), how.env, how.answer)
						if i := strings.IndexAny(all, valueRunes); i >= 0 {
							t.Errorf("%s, %s: part of the value shows: %q", value, where, all[max(0, i-60):min(len(all), i+60)])
						}
					}
				}
			})
		}
	}
}

// A value with a line end or other white space around it is found in text that
// was trimmed, as the error of a command is.
func TestATrimmedCredentialDoesNotShow(t *testing.T) {
	for _, secret := range []string{"ψωξζλθβγδηκμ\n", "ψωξζλθ\r\nβγδηκμ\r\n", "ψωξζλθβγδηκμ \n", "\nψωξζλθβγδηκμ"} {
		step := &telling{secret: secret, apply: true, trims: true}
		all := shown(t, runner(t, step), Env{}, "")
		if strings.ContainsAny(all, valueRunes) || !strings.Contains(all, "[redacted]") {
			t.Errorf("%q: %s", secret, all)
		}
	}
}

// doing is not done until apply ran.
type doing struct {
	apply func(context.Context, *Env) error
	done  bool
}

func (*doing) Name() string                                { return "do" }
func (d *doing) Check(context.Context, *Env) (bool, error) { return d.done, nil }

func (d *doing) Apply(ctx context.Context, env *Env) error {
	d.done = true
	return d.apply(ctx, env)
}

// holds makes a credential of password that the revoke fails with revoke.
func holds(ctx context.Context, password string, revoke error) error {
	data, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return err
	}
	_, err = cred.From(ctx).Get(ctx, "database/creds/"+password, func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease", Data: data, Revoke: func(context.Context) error { return revoke }}, nil
	})
	return err
}

func TestTextWithoutACredentialIsNotChangedWhileOneIsHeld(t *testing.T) {
	const coloured = "\x1b[32mdone\x1b[0m\r"
	step := &doing{apply: func(ctx context.Context, env *Env) error {
		if err := holds(ctx, "ψωξζλθβγδηκμ", nil); err != nil {
			return err
		}
		io.WriteString(env.Out, coloured+"\n")
		return errors.New(coloured)
	}}
	var out bytes.Buffer
	var events []Event
	err := runner(t, step).Run(t.Context(), &Env{Out: &out, Events: collect(&events)})
	if err == nil || !strings.Contains(err.Error(), coloured) {
		t.Errorf("the error changed: %q", err)
	}
	if !strings.Contains(out.String(), coloured+"\n") {
		t.Errorf("the output changed: %q", out.String())
	}
	if !slices.ContainsFunc(events, func(e Event) bool { return e.Error == coloured }) {
		t.Error("no event has the error as it was")
	}
}

// One credential's revoke may say the value of another the run holds. The
// warning puts it on one line, after which it would no longer be found.
func TestARevokeWarningDoesNotShowAnotherCredential(t *testing.T) {
	step := &doing{apply: func(ctx context.Context, _ *Env) error {
		if err := holds(ctx, "ψωξζλθ\r\nβγδηκμ", nil); err != nil {
			return err
		}
		return holds(ctx, "πρστυφπρστυφ", errors.New("no: ψωξζλθ\r\nβγδηκμ"))
	}}
	var prompt bytes.Buffer
	if err := runner(t, step).Run(t.Context(), &Env{Out: io.Discard, Prompt: &prompt}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt.String(), "not revoked: no: [redacted]") {
		t.Errorf("%s", prompt.String())
	}
}

// A writer says it took all it was given, whatever it wrote instead.
func TestTheRedactingWriterReturnsTheLengthItWasGiven(t *testing.T) {
	scrub := &scrubber{}
	scrub.add([]string{"ψωξζλθβγδηκμ"})
	const given = "key ψωξζλθβγδηκμ\n"
	n, err := scrub.writer(io.Discard).Write([]byte(given))
	if n != len(given) || err != nil {
		t.Errorf("Write = %d, %v, want %d", n, err, len(given))
	}
}
