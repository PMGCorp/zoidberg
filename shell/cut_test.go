package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/cred"
	"github.com/PMGCorp/zoidberg/internal/limit"
)

// runValue is the value of a credential made for a run. No other text in these
// tests holds any of its characters, so one of them in what is shown is a part
// of the value.
const runValue = "ψωξζλθβγδηκμπρστυφ"

// fetch is a step that only gets a credential made for the run.
type fetch struct{ value string }

func (fetch) Name() string { return "fetch" }
func (f fetch) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	_, err := cred.From(ctx).Get(ctx, "kv/app", func(context.Context) (*cred.Cred, error) {
		return &cred.Cred{ID: "lease-1", Data: []byte(`{"token":"` + f.value + `"}`), Expires: time.Now().Add(time.Hour),
			Revoke: func(context.Context) error { return nil }}, nil
	})
	return true, err
}
func (fetch) Apply(context.Context, *engine.Env) error { return nil }

// runAfterFetch runs step after one that got a credential holding runValue, and
// returns what the run keeps and shows.
func runAfterFetch(t *testing.T, step engine.Step) map[string]string {
	t.Helper()
	dir := t.TempDir()
	state, history := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	r := &engine.Runner{Steps: []engine.Step{fetch{runValue}, step}, StatePath: state, AuditPath: history}
	var out strings.Builder
	err := r.Run(t.Context(), &engine.Env{Out: &out})
	kept := map[string]string{"output": out.String()}
	if err != nil {
		kept["error"] = err.Error()
	}
	for name, path := range map[string]string{"state": state, "history": history} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		kept[name] = string(data)
	}
	return kept
}

// printing returns a command that prints the file it writes text to.
func printing(t *testing.T, text, then string) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "text")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"sh", "-c", `cat "$0"` + then, path}
}

func noPart(t *testing.T, into int, kept map[string]string) {
	t.Helper()
	for where, text := range kept {
		if i := strings.IndexAny(text, runValue); i >= 0 {
			t.Fatalf("cut %d bytes in: the %s shows part of the value: %q", into, where, text[i:min(len(text), i+60)])
		}
	}
}

// A command's output and stderr are kept up to 1 MiB, which may end inside a
// credential another step got, whether or not this step has Secrets.
func TestTextCutAt1MiBShowsNoPartOfARunCredential(t *testing.T) {
	for name, secrets := range map[string]map[string]string{"no secrets": nil, "secrets": {"DB_PASS": "env:PW"}} {
		step := func(argv []string) *Step {
			return &Step{StepName: "s", ApplyArgv: argv, Secrets: secrets, Resolver: refs{"env:PW": hunter}}
		}
		t.Run(name+"/output", func(t *testing.T) {
			for into := 1; into < len(runValue); into++ {
				kept := runAfterFetch(t, step(printing(t, strings.Repeat("x", limit.Max-into)+runValue, "")))
				if !strings.Contains(kept["output"], "xxx") || kept["error"] != "" {
					t.Fatalf("output = %d bytes, error = %q", len(kept["output"]), kept["error"])
				}
				noPart(t, into, kept)
			}
		})
		t.Run(name+"/stderr", func(t *testing.T) {
			// With white space before it, the end of stderr starts the message.
			for into := 1; into < len(runValue); into++ {
				kept := runAfterFetch(t, step(printing(t, strings.Repeat(" ", limit.Max-into)+runValue, " >&2; exit 3")))
				if !strings.Contains(kept["error"], "exit status 3") {
					t.Fatalf("error = %.200q", kept["error"])
				}
				noPart(t, into, kept)
			}
		})
	}
}

// DoneWhen reads what the check printed, a run credential in it included, when
// the step has no Secrets.
func TestDoneWhenReadsTheCheckAsPrinted(t *testing.T) {
	var got string
	step := &Step{StepName: "s", CheckArgv: printing(t, "user "+runValue+"\n", ""), ApplyArgv: []string{"true"},
		DoneWhen: func(stdout string) bool { got = stdout; return true }}
	runAfterFetch(t, step)
	if got != "user "+runValue {
		t.Errorf("DoneWhen read %q", got)
	}
}

// direct is a step of someone's own that runs a command with Exec.
type direct struct{ argv []string }

func (direct) Name() string                                     { return "direct" }
func (direct) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (d direct) Apply(ctx context.Context, _ *engine.Env) error {
	_, _, err := Exec{}.Run(ctx, d.argv[0], d.argv[1:]...)
	return err
}

func TestAnErrorOfExecCutAt1MiBShowsNoPartOfARunCredential(t *testing.T) {
	for into := 1; into < len(runValue); into++ {
		argv := printing(t, strings.Repeat(" ", limit.Max-into)+runValue, " >&2; exit 3")
		noPart(t, into, runAfterFetch(t, direct{argv}))
		noPart(t, into, runAfterFetch(t, &Step{StepName: "s", ApplyArgv: argv, From: "a.sh line 1"}))
	}
}

// An ExitError of another Executor carries nothing of the run: the step takes the
// credentials out.
func TestAnotherExecutorsCutTextShowsNoPartOfARunCredential(t *testing.T) {
	for into := 1; into < len(runValue); into++ {
		text := []byte(strings.Repeat(" ", limit.Max-into) + runValue[:into])
		made := &ExitError{Argv: []string{"c"}, Code: 3, Stderr: text}
		for _, secrets := range []map[string]string{nil, {"DB_PASS": "env:PW"}} {
			fake := &Fake{Func: func([]string) ([]byte, []byte, error) { return nil, text, made }}
			noPart(t, into, runAfterFetch(t, &Step{StepName: "s", ApplyArgv: []string{"c"}, Exec: fake,
				Secrets: secrets, Resolver: refs{"env:PW": hunter}}))
		}
		if made.hide != nil || len(made.Stderr) != limit.Max {
			t.Fatal("the executor's own error was changed")
		}
	}
}

// What holds no credential is shown byte for byte, control characters and all,
// whether or not it was cut.
func TestOrdinaryOutputIsShownAsItWas(t *testing.T) {
	for name, text := range map[string]string{"short": "a\r\n\x1b[1mb\x00\n", "cut": "a\r\n" + strings.Repeat("x", limit.Max)} {
		kept := runAfterFetch(t, &Step{StepName: "s", ApplyArgv: printing(t, text, "")})
		if want := text[:min(len(text), limit.Max)]; !strings.Contains(kept["output"], "skipped     fetch\n"+want+"applied") {
			t.Errorf("%s: output of %d bytes is not what was printed", name, len(kept["output"]))
		}
	}
	kept := runAfterFetch(t, &Step{StepName: "s", ApplyArgv: printing(t, "a\r\n\x1b[1mb\n", " >&2; exit 3")})
	if !strings.Contains(kept["error"], "exit status 3: a\r\n\x1b[1mb") {
		t.Errorf("error = %q", kept["error"])
	}
}
