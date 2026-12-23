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

// telling is a step whose Describe lets the value of its credential into what
// it says, or into its error.
type telling struct {
	secret, before string
	fails          bool
}

func (*telling) Name() string                                     { return "tell" }
func (*telling) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (*telling) Apply(context.Context, *engine.Env) error         { return nil }

func (s *telling) Describe(ctx context.Context, _ *engine.Env) (string, error) {
	data, err := json.Marshal(map[string]string{"password": s.secret})
	if err != nil {
		return "", err
	}
	if _, err := cred.From(ctx).Get(ctx, "database/creds/app", func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease-1", Data: data, Revoke: func(context.Context) error { return nil }}, nil
	}); err != nil {
		return "", err
	}
	if s.fails {
		return "", errors.New(s.before + s.secret)
	}
	return s.before + s.secret, nil
}

// A plan file, what plan show says of it and what making it prints hold no part
// of a credential that a step said it would change.
func TestAPlanFileNeverHoldsACredentialFromAStepsChanges(t *testing.T) {
	// The runes of the values are in nothing else a plan holds.
	const runes = "ψωξζλθβγδηκμπρστυφ"
	for name, secret := range map[string]string{
		"one line":         "ψωξζλθβγδηκμ",
		"three lines":      "ψωξζλθ\nβγδηκμ\nπρστυφ",
		"CRLF":             "ψωξζλθ\r\nβγδηκμ\r\nπρστυφ",
		"trailing newline": "ψωξζλθβγδηκμ\n",
	} {
		for where, before := range map[string]string{"first": "", "byte 199": strings.Repeat("a", 199), "line 29": strings.Repeat("x\n", 28)} {
			for _, fails := range []bool{false, true} {
				p := newPctx(t, planConfig)
				systems := p.tool.systems()
				systems[0].Resources[0].Actions[0].Build = func(Values) ([]engine.Step, error) {
					return []engine.Step{&telling{secret: secret, before: before, fails: fails}}, nil
				}
				run := func(args ...string) string {
					out, errOut, err := execute(t.Context(), p.state, systems, strings.NewReader(""), append([]string{"--config", p.cfg}, args...)...)
					if err != nil {
						t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
					}
					return out + errOut
				}
				all := run("--target", "prod", "s", "r", "ship", "--plan", p.plan, "--reason", "CHG-1")
				all += run("plan", "show", p.plan)
				data, err := os.ReadFile(p.plan)
				if err != nil {
					t.Fatal(err)
				}
				all += string(data)
				if i := strings.IndexAny(all, runes); i >= 0 {
					t.Errorf("%s, %s, fails %v: part of the value shows: %q", name, where, fails, all[max(0, i-60):min(len(all), i+60)])
				}
			}
		}
	}
}
