package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/cred"
)

// measuredGate is a gate that shows what *says holds.
func measuredGate(summary string, says *string) *engine.Gate {
	return &engine.Gate{StepName: "go", Summary: summary, Measured: engine.TextFrom(func(context.Context, *engine.Env) (string, error) {
		return *says, nil
	})}
}

// A plan holds the text as it was when the plan was made, and applies after
// the number moved: the text isn't a change that was approved.
func TestAPlanAppliesAfterTheMeasuredTextMoved(t *testing.T) {
	p := newPctx(t, planConfig)
	says := "lag 3 s"
	change := &fakeStep{name: "b"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship", Version: "1", Params: []Param{{Name: "host"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{measuredGate("", &says), change}, nil
		},
	}}}}}}
	run := func(stdin string, args ...string) string {
		out, errOut, err := execute(t.Context(), p.state, systems, strings.NewReader(stdin), append([]string{"--config", p.cfg}, args...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
		}
		return out + errOut
	}
	as(t, "alice")
	run("", "--target", "prod", "s", "r", "ship", "--plan", p.plan, "--reason", "CHG-1")
	if data, err := os.ReadFile(p.plan); err != nil || !strings.Contains(string(data), "lag 3 s") {
		t.Fatalf("the plan lacks the text: %v\n%s", err, data)
	}
	if shown := run("", "plan", "show", p.plan); !strings.Contains(shown, "lag 3 s") {
		t.Errorf("plan show:\n%s", shown)
	}
	as(t, "bob")
	run("", "plan", "approve", p.plan)
	says = "lag 90 s"
	out := run("yes\n", "apply", p.plan)
	if change.applies != 1 || !strings.Contains(out, "lag 90 s") {
		t.Errorf("apply: %d applies\n%s", change.applies, out)
	}
}

// A credential made for the run is taken out of the text in a plan file too,
// one of several lines and one the cut would go through included.
func TestAPlanFileNeverHoldsACredentialFromTheMeasuredText(t *testing.T) {
	for name, tt := range map[string]struct {
		secret, before string
		fails          bool
	}{
		"one line":                    {"s3cr3t-pw", "connected with ", false},
		"several lines":               {"-----BEGIN KEY-----\nMIIEvAIBADAN\n-----END KEY-----", "connected with ", false},
		"across the cut":              {"s3cr3t-pw", strings.Repeat("a", 196), false},
		"across the cut, in an error": {"s3cr3t-pw", strings.Repeat("a", 196-len("couldn't read the text to show here: ")), true},
		"several lines, in an error":  {"-----BEGIN KEY-----\nMIIEvAIBADAN\n-----END KEY-----", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(map[string]string{"password": tt.secret})
			if err != nil {
				t.Fatal(err)
			}
			p := newPctx(t, planConfig)
			read := engine.TextFrom(func(ctx context.Context, _ *engine.Env) (string, error) {
				c, err := cred.From(ctx).Get(ctx, "database/creds/app", func(context.Context) (*cred.Cred, error) {
					return &cred.Cred{ID: "lease-1", Data: data, Revoke: func(context.Context) error { return nil }}, nil
				})
				if err != nil {
					return "", err
				}
				says := tt.before + strings.Join(c.Values(), "")
				if tt.fails {
					return "", errors.New(says)
				}
				return says, nil
			})
			systems := p.tool.systems()
			systems[0].Resources[0].Actions[0].Build = func(Values) ([]engine.Step, error) {
				return []engine.Step{&engine.Gate{StepName: "go", Measured: read}, p.tool.b}, nil
			}
			out, errOut, err := execute(t.Context(), p.state, systems, strings.NewReader(""), "--config", p.cfg, "--target", "prod", "s", "r", "ship", "--plan", p.plan, "--reason", "CHG-1")
			if err != nil {
				t.Fatalf("%v\n%s\n%s", err, out, errOut)
			}
			data, err = os.ReadFile(p.plan)
			all := string(data) + out + errOut
			if err != nil || strings.Contains(all, "s3cr") || strings.Contains(all, "MIIEv") || !strings.Contains(all, "[red") {
				t.Errorf("%v\n%s", err, all)
			}
		})
	}
}

// A second person is told that the run showed a text they don't see.
func TestConfirmSaysTheMeasuredTextIsNotShown(t *testing.T) {
	for _, summary := range []string{"", "Go live."} {
		w := newConfirmWorld(t, confirmConfig)
		says := "lag 3 s"
		systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
			Name: "go", Version: "1", Params: []Param{{Name: "host"}},
			Build: func(Values) ([]engine.Step, error) {
				return []engine.Step{measuredGate(summary, &says), w.tool.post}, nil
			},
		}}}}}}
		w.as("carol")
		_, errOut, err := w.execute(systems, "", "--target", "team", "s", "r", "go", "--confirm-wait", "0")
		if !engine.Awaited(err) || !strings.Contains(errOut, "lag 3 s") {
			t.Fatalf("the run: %v\n%s", err, errOut)
		}
		run := w.awaiting("go")
		w.as("alice")
		_, errOut, err = w.execute(systems, "", "runs", "confirm", run, "go", "--yes")
		if err != nil || !strings.Contains(errOut, "it isn't shown here, so ask them for it") || strings.Contains(errOut, "lag 3") || strings.Contains(errOut, "plan of the steps") || summary != "" && !strings.Contains(errOut, summary) {
			t.Errorf("confirm, summary %q: %v\n%s", summary, err, errOut)
		}
	}
}

func TestDocsOfAGateWithMeasuredText(t *testing.T) {
	says := ""
	for _, tt := range []struct {
		gate *engine.Gate
		want []string
	}{
		{measuredGate("", &says), []string{"the run asks before going on, after showing text it reads at that moment.\n"}},
		{&engine.Gate{StepName: "go", Plan: true, Measured: measuredGate("", &says).Measured}, []string{"after showing text it reads at that moment and the plan of the steps up to the next confirmation.\n"}},
		{measuredGate("Fail over.", &says), []string{"after showing:\n", "Fail over.\n", "Then it shows text it reads at that moment.\n"}},
		{&engine.Gate{StepName: "go"}, []string{"after showing the plan of the steps up to the next confirmation.\n"}},
	} {
		out := docsOf(t, tt.gate, &fakeStep{name: "change"})
		for _, want := range tt.want {
			if !strings.Contains(out, want) {
				t.Errorf("docs lack %q:\n%s", want, out)
			}
		}
	}
}
